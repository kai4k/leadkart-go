package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// claimBatch bounds one claim transaction: at most this many customers are locked and assigned at a time.
const claimBatch = 500

// claimRounds bounds the batches of one claim: every round ends the wait of every customer it locks, so
// it stops long before unless a company holds more waiting customers of one member than this allows.
const claimRounds = 1000

// ClaimOwnersCommand asks to give the customers waiting on their owner to Members, who just joined the
// company or changed their keys (Identity's member events).
type ClaimOwnersCommand struct {
	TenantID tenancy.ID
	Members  []string
}

// ClaimWaitingCommand asks to give LeadIDs, customers an import chunk just landed, to the owner they wait
// on when that member is in the company by now (the chunk read the directory before the member arrived).
type ClaimWaitingCommand struct {
	TenantID tenancy.ID
	LeadIDs  []crmlead.ID
}

// ClaimOwnersResult names the customers each member was given (a customer someone owned already only
// stopped waiting and is not named).
type ClaimOwnersResult struct {
	Claimed map[string][]crmlead.ID
}

// ClaimOwnersHandler closes the wait of imported customers on their owner (lane OW): a customer whose
// import named its owner by a mobile or email nobody held lands waiting on that key, and is given to the
// member who holds it when one does, assigned by its importer with the import reason, in one batch per
// call, its history written in the same transaction. A customer reassigned by hand meanwhile waits on
// nobody any more (the assignment cleared the keys) and is left alone. The customers are locked in id
// order, in bounded batches, and stored by one statement per batch.
type ClaimOwnersHandler struct {
	uow          pg.TenantUnitOfWork
	waits        crmlead.OwnerWaits
	owners       OwnerDirectory
	persons      PersonMembershipReader
	history      assignmenthistory.Repository
	now          func() time.Time
	newHistoryID func() assignmenthistory.ID
	newBatchID   func() uuid.UUID
}

// NewClaimOwnersHandler wires the handler; every dependency is required.
func NewClaimOwnersHandler(uow pg.TenantUnitOfWork, waits crmlead.OwnerWaits, owners OwnerDirectory, history assignmenthistory.Repository,
	now func() time.Time, newHistoryID func() assignmenthistory.ID, newBatchID func() uuid.UUID,
) ClaimOwnersHandler {
	if uow == nil || waits == nil || owners == nil || history == nil || now == nil || newHistoryID == nil || newBatchID == nil {
		panic("command: NewClaimOwnersHandler all dependencies required")
	}
	return ClaimOwnersHandler{uow: uow, waits: waits, owners: owners, history: history, now: now, newHistoryID: newHistoryID, newBatchID: newBatchID}
}

// Handle gives every customer of the company waiting on a key one of the members holds to the member the
// company's directory names for it. The members' keys only find the customers; who gets each is decided
// once it is locked ([ClaimOwnersHandler.claim]), so the email's holder wins whichever member's event
// asked, and a member who left meanwhile is given nothing. It stops when a round finds fewer than a batch,
// or settles none of what it found (a customer whose key names nobody now keeps waiting).
func (h ClaimOwnersHandler) Handle(ctx context.Context, cmd ClaimOwnersCommand) (ClaimOwnersResult, error) {
	out := ClaimOwnersResult{Claimed: map[string][]crmlead.ID{}}
	if len(cmd.Members) == 0 {
		return out, nil
	}
	held, err := h.owners.OwnerKeysOf(ctx, cmd.TenantID, cmd.Members)
	if err != nil {
		return out, fmt.Errorf("claim owners: member keys: %w", err)
	}
	var keys crmlead.OwnerKeySet
	for _, k := range held {
		if k.Mobile != "" {
			keys.Mobiles = append(keys.Mobiles, k.Mobile)
		}
		if k.Email != "" {
			keys.Emails = append(keys.Emails, k.Email)
		}
	}
	if keys.IsEmpty() {
		return out, nil
	}
	batch := h.newBatchID().String()
	for range claimRounds {
		var (
			ids   []crmlead.ID
			round claimRound
		)
		err := h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
			var err error
			if ids, err = h.waits.ListIDsByPendingOwners(ctx, cmd.TenantID, keys, claimBatch); err != nil || len(ids) == 0 {
				return err
			}
			round, err = h.claim(ctx, cmd.TenantID, ids, batch)
			return err
		})
		if err != nil {
			return out, fmt.Errorf("claim owners: %w", err)
		}
		out.add(round.assigned)
		if len(ids) < claimBatch || round.settled == 0 {
			return out, nil
		}
	}
	return out, nil
}

// ClaimWaiting gives the customers among LeadIDs still waiting on a key some current member holds to that
// member.
func (h ClaimOwnersHandler) ClaimWaiting(ctx context.Context, cmd ClaimWaitingCommand) (ClaimOwnersResult, error) {
	out := ClaimOwnersResult{Claimed: map[string][]crmlead.ID{}}
	for start := 0; start < len(cmd.LeadIDs); start += claimBatch {
		ids := cmd.LeadIDs[start:min(start+claimBatch, len(cmd.LeadIDs))]
		var round claimRound
		err := h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
			var err error
			round, err = h.claim(ctx, cmd.TenantID, ids, h.newBatchID().String())
			return err
		})
		if err != nil {
			return out, fmt.Errorf("claim waiting owners: %w", err)
		}
		out.add(round.assigned)
	}
	return out, nil
}

// claimRound is what one claim transaction did: the customers each member was given, and how many
// customers it settled (given, or only ended the wait of one someone owned already).
type claimRound struct {
	assigned map[string][]crmlead.ID
	settled  int
}

// add merges a committed round into the result (never a round whose transaction may yet roll back).
func (r ClaimOwnersResult) add(assigned map[string][]crmlead.ID) {
	for member, ls := range assigned {
		r.Claimed[member] = append(r.Claimed[member], ls...)
	}
}

// claim locks the customers among ids still waiting on an owner, asks the directory who holds the keys they
// wait on now, gives each to the member its keys name (the email's holder first) and writes the history of
// the ones assigned, in the transaction on ctx. What it did counts only once that transaction commits.
func (h ClaimOwnersHandler) claim(ctx context.Context, tenantID tenancy.ID, ids []crmlead.ID, batch string) (claimRound, error) {
	round := claimRound{assigned: map[string][]crmlead.ID{}}
	waiting, err := h.waits.ListPendingOwners(ctx, tenantID, ids)
	if err != nil || len(waiting) == 0 {
		return round, err
	}
	var keys crmlead.OwnerKeySet
	claimable := make([]crmlead.ID, 0, len(waiting))
	for id, k := range waiting {
		claimable = append(claimable, id)
		if k.Mobile != "" {
			keys.Mobiles = append(keys.Mobiles, k.Mobile)
		}
		if k.Email != "" {
			keys.Emails = append(keys.Emails, k.Email)
		}
	}
	m, err := h.owners.MembersByOwnerKeys(ctx, tenantID, keys)
	if err != nil {
		return round, fmt.Errorf("owners: %w", err)
	}
	now := h.now()
	var entries []*assignmenthistory.Entry
	err = h.waits.UpdateByIDs(ctx, tenantID, claimable, func(l *crmlead.CrmLead) (bool, error) {
		k := l.PendingOwner()
		member := m.memberOf(k)
		if member == "" {
			return false, nil
		}
		owned := l.AssigneeMembershipID() != ""
		changed, err := l.ClaimOwner(k, member, batch, now)
		if err != nil || !changed {
			return changed, err
		}
		round.settled++
		if owned {
			return true, nil
		}
		e, err := ownerHistory(l, h.newHistoryID(), batch, now)
		if err != nil {
			return false, err
		}
		entries = append(entries, e)
		round.assigned[member] = append(round.assigned[member], l.ID())
		return true, nil
	})
	if err != nil {
		return claimRound{}, err
	}
	if err := h.history.AddMany(ctx, tenantID, entries); err != nil {
		return claimRound{}, fmt.Errorf("owner history: %w", err)
	}
	return round, nil
}

// PersonMembershipReader is Identity's answer to which companies a person is a current member (not Left) of, and
// by which membership, bound at the composition root (lane OW round 1).
type PersonMembershipReader interface {
	CurrentMembershipsOf(ctx context.Context, personID string) (map[tenancy.ID][]string, error)
}

// errPersonsNotWired is a claim for a person on a handler built without [ClaimOwnersHandler.WithPersons].
var errPersonsNotWired = errors.New("claim owners: a claim for a person but no person memberships are wired")

// WithPersons wires the person's memberships [ClaimOwnersHandler.ClaimForPerson] fans out over. The worker
// always wires it.
func (h ClaimOwnersHandler) WithPersons(p PersonMembershipReader) ClaimOwnersHandler {
	if p == nil {
		panic("command: ClaimOwnersHandler.WithPersons persons required")
	}
	h.persons = p
	return h
}

// ClaimForPersonCommand asks to give the customers waiting on PersonID's keys to them, in every company they
// are a current member of (LeadKart staff changed their sign-in email, which re-addresses them everywhere).
type ClaimForPersonCommand struct {
	PersonID string
}

// ClaimForPerson is [ClaimOwnersHandler.Handle] for each company the person is a current member of, by that
// membership. A failure stops it; a redelivery claims again what is still waiting (every claim ends the
// wait it settles).
func (h ClaimOwnersHandler) ClaimForPerson(ctx context.Context, cmd ClaimForPersonCommand) (ClaimOwnersResult, error) {
	out := ClaimOwnersResult{Claimed: map[string][]crmlead.ID{}}
	if h.persons == nil {
		return out, errPersonsNotWired
	}
	byCompany, err := h.persons.CurrentMembershipsOf(ctx, cmd.PersonID)
	if err != nil {
		return out, fmt.Errorf("claim owners: person memberships: %w", err)
	}
	for tenantID, members := range byCompany {
		got, err := h.Handle(ctx, ClaimOwnersCommand{TenantID: tenantID, Members: members})
		out.add(got.Claimed)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
