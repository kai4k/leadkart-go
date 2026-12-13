package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// claimBatch bounds one claim transaction: at most this many customers are locked and assigned at a time.
const claimBatch = 500

// claimRounds bounds the batches of one claim: every round ends the wait of every customer it locks, so
// it stops long before unless a company holds more waiting customers of one member than this allows.
const claimRounds = 1000

// ClaimOwnersCommand asks to give the customers waiting on their owner to Members, who just joined the
// company or changed their keys (Identity's member events).
type ClaimOwnersCommand struct {
	TenantID tenant.ID
	Members  []string
}

// ClaimWaitingCommand asks to give LeadIDs, customers an import chunk just landed, to the owner they wait
// on when that member is in the company by now (the chunk read the directory before the member arrived).
type ClaimWaitingCommand struct {
	TenantID tenant.ID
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

// Handle gives every customer of the company waiting on a key one of the members holds to that member.
func (h ClaimOwnersHandler) Handle(ctx context.Context, cmd ClaimOwnersCommand) (ClaimOwnersResult, error) {
	out := ClaimOwnersResult{Claimed: map[string][]crmlead.ID{}}
	if len(cmd.Members) == 0 {
		return out, nil
	}
	held, err := h.owners.OwnerKeysOf(ctx, cmd.TenantID, cmd.Members)
	if err != nil {
		return out, fmt.Errorf("claim owners: member keys: %w", err)
	}
	m := OwnerMatches{ByMobile: map[string]string{}, ByEmail: map[string]string{}}
	var keys crmlead.OwnerKeySet
	for member, k := range held {
		if k.Mobile != "" {
			m.ByMobile[k.Mobile] = member
			keys.Mobiles = append(keys.Mobiles, k.Mobile)
		}
		if k.Email != "" {
			m.ByEmail[k.Email] = member
			keys.Emails = append(keys.Emails, k.Email)
		}
	}
	if keys.IsEmpty() {
		return out, nil
	}
	batch := h.newBatchID().String()
	for range claimRounds {
		var ids []crmlead.ID
		err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
			var err error
			if ids, err = h.waits.ListIDsByPendingOwners(ctx, cmd.TenantID, keys, claimBatch); err != nil || len(ids) == 0 {
				return err
			}
			return h.claim(ctx, cmd.TenantID, ids, m, batch, out)
		})
		if err != nil {
			return out, fmt.Errorf("claim owners: %w", err)
		}
		if len(ids) < claimBatch {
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
		err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
			waiting, err := h.waits.ListPendingOwners(ctx, cmd.TenantID, ids)
			if err != nil || len(waiting) == 0 {
				return err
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
			m, err := h.owners.MembersByOwnerKeys(ctx, cmd.TenantID, keys)
			if err != nil {
				return fmt.Errorf("owners: %w", err)
			}
			return h.claim(ctx, cmd.TenantID, claimable, m, h.newBatchID().String(), out)
		})
		if err != nil {
			return out, fmt.Errorf("claim waiting owners: %w", err)
		}
	}
	return out, nil
}

// claim locks ids, gives each waiting customer to the member its keys name (the email's holder first) and
// writes the history of the ones assigned, in the transaction on ctx.
func (h ClaimOwnersHandler) claim(ctx context.Context, tenantID tenant.ID, ids []crmlead.ID, m OwnerMatches, batch string, out ClaimOwnersResult) error {
	now := h.now()
	var entries []*assignmenthistory.Entry
	assigned := map[string][]crmlead.ID{}
	err := h.waits.UpdateByIDs(ctx, tenantID, ids, func(l *crmlead.CrmLead) (bool, error) {
		k := l.PendingOwner()
		member := m.memberOf(k)
		if member == "" {
			return false, nil
		}
		owned := l.AssigneeMembershipID() != ""
		changed, err := l.ClaimOwner(k, member, batch, now)
		if err != nil || !changed || owned {
			return changed, err
		}
		e, err := ownerHistory(l, h.newHistoryID(), batch, now)
		if err != nil {
			return false, err
		}
		entries = append(entries, e)
		assigned[member] = append(assigned[member], l.ID())
		return true, nil
	})
	if err != nil {
		return err
	}
	if err := h.history.AddMany(ctx, tenantID, entries); err != nil {
		return fmt.Errorf("owner history: %w", err)
	}
	for member, ls := range assigned {
		out.Claimed[member] = append(out.Claimed[member], ls...)
	}
	return nil
}
