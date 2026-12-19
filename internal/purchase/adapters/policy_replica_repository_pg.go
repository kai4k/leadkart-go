package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// PolicyReplicaRepository is Purchase's own event-fed replica of the company commerce policy (ADR 0070
// D6, addendum G4; review GOR-I4): it implements [command.PolicyReplicaStore] (written by the
// companysettings event subscriber) and [command.TolerancesReader] (the policy's purchase group, read
// by the receipt and bill handlers). Every method joins the transaction on ctx (a second pooled
// connection taken while the caller holds one deadlocks the pool), else opens a tenant transaction.
type PolicyReplicaRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewPolicyReplicaRepository wires the repository.
func NewPolicyReplicaRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PolicyReplicaRepository {
	return &PolicyReplicaRepository{tx: tx, q: db.New(pool)}
}

var (
	_ command.PolicyReplicaStore = (*PolicyReplicaRepository)(nil)
	_ command.TolerancesReader   = (*PolicyReplicaRepository)(nil)
)

// ErrPolicyReplicaNotFound is the internal "no row" answer of the replica read; ReadPolicy turns it
// into commercepolicy.Initial().
var ErrPolicyReplicaNotFound = errors.New("purchase policy replica: not found")

// StoreIfNewer satisfies [command.PolicyReplicaStore].
func (r *PolicyReplicaRepository) StoreIfNewer(ctx context.Context, tenantID tenant.ID, policy commercepolicy.Versioned) (bool, error) {
	tid, err := parseID("tenant id", tenantID.String())
	if err != nil {
		return false, err
	}
	raw, err := commercepolicy.Encode(policy.Policy)
	if err != nil {
		return false, fmt.Errorf("purchase policy replica: %w", err)
	}
	var stored bool
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, qerr := r.q.WithTx(tx).StorePolicyReplicaIfNewer(ctx, db.StorePolicyReplicaIfNewerParams{
			TenantID: pgconv.PgUUID(tid), Version: policy.Version, Policy: raw,
		})
		stored = n > 0
		return qerr
	})
	if err != nil {
		return false, fmt.Errorf("purchase policy replica: store: %w", err)
	}
	return stored, nil
}

// ReadPolicy answers the stored policy, or the defaults at version 0 (commercepolicy.Initial) when
// none is stored.
func (r *PolicyReplicaRepository) ReadPolicy(ctx context.Context, tenantID tenant.ID) (commercepolicy.Versioned, error) {
	tid, err := parseID("tenant id", tenantID.String())
	if err != nil {
		return commercepolicy.Versioned{}, err
	}
	var out commercepolicy.Versioned
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, gerr := r.q.WithTx(tx).GetPolicyReplica(ctx, pgconv.PgUUID(tid))
		if errors.Is(gerr, pgx.ErrNoRows) {
			return ErrPolicyReplicaNotFound
		}
		if gerr != nil {
			return gerr
		}
		pol, derr := commercepolicy.Decode(row.Policy)
		if derr != nil {
			return derr
		}
		out = commercepolicy.Versioned{Version: row.Version, Policy: pol}
		return nil
	})
	if errors.Is(err, ErrPolicyReplicaNotFound) {
		return commercepolicy.Initial(), nil
	}
	if err != nil {
		return commercepolicy.Versioned{}, fmt.Errorf("purchase policy replica: read: %w", err)
	}
	return out, nil
}

// PurchaseTolerances satisfies [command.TolerancesReader]: the policy's purchase group (the defaults
// where none is stored).
func (r *PolicyReplicaRepository) PurchaseTolerances(ctx context.Context, tenantID tenant.ID) (command.Tolerances, error) {
	v, err := r.ReadPolicy(ctx, tenantID)
	if err != nil {
		return command.Tolerances{}, err
	}
	// policy-reads: purchase.over_receipt_bps purchase.rate_tolerance_bps purchase.invoice_total_tolerance_paise
	p := v.Policy.Purchase
	return command.Tolerances{OverReceiptBps: p.OverReceiptBps, RateToleranceBps: p.RateToleranceBps,
		InvoiceTotalTolerancePaise: p.InvoiceTotalTolerancePaise}, nil
}
