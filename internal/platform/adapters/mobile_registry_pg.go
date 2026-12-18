package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// MobileRegistry is the pgx implementation of [unverifiedcontact.MobileClaimer]. It runs on the transaction in ctx (the
// writer's), takes a transaction-scoped advisory lock keyed by the number, then looks the number up. Two writers of one
// number queue on the lock, so the second sees the first's row once the first commits.
type MobileRegistry struct{ q *db.Queries }

// NewMobileRegistry wires the registry over the pool.
func NewMobileRegistry(pool *pgxpool.Pool) *MobileRegistry { return &MobileRegistry{q: db.New(pool)} }

// Claim implements [unverifiedcontact.MobileClaimer]. It needs the writer's transaction in ctx.
func (r *MobileRegistry) Claim(ctx context.Context, mobile string, except unverifiedcontact.ID) (*unverifiedcontact.Holder, bool, error) {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return nil, false, errors.New("mobile registry: Claim needs the writer's transaction")
	}
	return claimMobile(ctx, r.q.WithTx(tx), mobile, except)
}

func claimMobile(ctx context.Context, q *db.Queries, mobile string, except unverifiedcontact.ID) (*unverifiedcontact.Holder, bool, error) {
	exceptID := uuid.Nil
	if except != "" {
		id, err := uuid.Parse(except.String())
		if err != nil {
			return nil, false, fmt.Errorf("mobile registry: parse id: %w", err)
		}
		exceptID = id
	}
	if err := q.LockMobile(ctx, mobile); err != nil {
		return nil, false, fmt.Errorf("mobile registry: lock: %w", err)
	}
	marked, err := q.FindDoNotContactByMobile(ctx, db.FindDoNotContactByMobileParams{Mobile: mobile, ExceptID: pgconv.PgUUID(exceptID)})
	if err != nil {
		return nil, false, fmt.Errorf("mobile registry: do not contact: %w", err)
	}
	if len(marked) > 0 {
		return nil, false, fmt.Errorf("%w: the number carries the mark", unverifiedcontact.ErrDoNotContact)
	}
	live, err := q.FindLiveContactByMobile(ctx, db.FindLiveContactByMobileParams{Mobile: mobile, ExceptID: pgconv.PgUUID(exceptID)})
	if err != nil {
		return nil, false, fmt.Errorf("mobile registry: live contact: %w", err)
	}
	// A contact still in the queue is the holder. A verified one yields to its lead when that exists (the lead is what the
	// number is sold as), and holds the number itself while the lead is not written yet.
	verifiedOnly := len(live) > 0 && live[0].State == unverifiedcontact.StateVerified.String()
	if len(live) > 0 && !verifiedOnly {
		return contactHolder(live[0]), false, nil
	}
	lead, err := q.FindLeadByMobile(ctx, db.FindLeadByMobileParams{Mobile: mobile, ExceptID: pgconv.PgUUID(exceptID)})
	if err != nil {
		return nil, false, fmt.Errorf("mobile registry: lead: %w", err)
	}
	if len(lead) > 0 {
		return &unverifiedcontact.Holder{
			Kind: unverifiedcontact.HolderLead, ID: uuidStringIfValid(lead[0].ID), State: lead[0].ListingState, At: pgconv.TimeFromPg(lead[0].CreatedAt),
		}, false, nil
	}
	if verifiedOnly {
		return contactHolder(live[0]), false, nil
	}
	rejected, err := q.FindRejectedContactByMobile(ctx, db.FindRejectedContactByMobileParams{Mobile: mobile, ExceptID: pgconv.PgUUID(exceptID)})
	if err != nil {
		return nil, false, fmt.Errorf("mobile registry: rejected contact: %w", err)
	}
	return nil, len(rejected) > 0, nil
}

func contactHolder(c db.FindLiveContactByMobileRow) *unverifiedcontact.Holder {
	return &unverifiedcontact.Holder{Kind: unverifiedcontact.HolderContact, ID: uuidStringIfValid(c.ID), State: c.State, At: pgconv.TimeFromPg(c.CreatedAt)}
}
