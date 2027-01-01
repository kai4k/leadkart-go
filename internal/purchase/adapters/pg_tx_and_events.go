// Package adapters holds the Purchase module's outbound adapters (ADR 0002): the pgx/sqlc-backed
// repositories, the document-number allocator, the list and summary readers, and the outbox drain.
// Concrete types; app/ consumers depend on the domain repository interfaces.
package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// ErrNoTx is returned by an adapter that must run inside the document's own transaction (the number
// allocator) when ctx carries none: a number taken outside it could leak.
var ErrNoTx = errors.New("purchase adapters: no transaction in ctx (call from the document's transaction)")

// runInTx runs fn on the transaction in ctx (joining the caller's unit of work), or opens a tenant
// transaction when there is none. A repository write never takes a second connection inside a
// caller's transaction (the trap ADR 0072 named, kept by ADR 0086, Decision 9).
func runInTx(ctx context.Context, tx *pg.Transactor, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), fn)
}

// runInTxUpdate is the UpdateByID skeleton every repository shares (TDL UpdateFn): lock and load the
// aggregate, run the mutator, and persist only when it asks to. It joins the caller's transaction.
func runInTxUpdate[A comparable](
	ctx context.Context, txr *pg.Transactor, tenantID tenancy.ID,
	lock func(ctx context.Context, tx pgx.Tx) (A, error),
	mutator func(A) (bool, error),
	save func(ctx context.Context, tx pgx.Tx, a A) error,
) error {
	return runInTx(ctx, txr, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		a, err := lock(ctx, tx)
		if err != nil {
			return err
		}
		persist, err := mutator(a)
		if err != nil || !persist {
			return err
		}
		return save(ctx, tx, a)
	})
}

// parseID parses a domain id into the driver's uuid.
func parseID(what, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("purchase adapters: parse %s %q: %w", what, s, err)
	}
	return u, nil
}

// drainEvents maps the aggregate's domain events to integration events and writes them to the outbox
// in the same transaction as the mutation (ADR 0064/0067).
func drainEvents(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, domainEvents []any) error {
	if len(domainEvents) == 0 {
		return nil
	}
	tid, err := parseID("tenant_id", tenantID.String())
	if err != nil {
		return err
	}
	mapped, err := integrationevents.FromDomainEvents(domainEvents)
	if err != nil {
		return fmt.Errorf("purchase adapters: map events: %w", err)
	}
	return messaging.PublishOutbox(ctx, tx, integrationevents.Topic, tid, mapped)
}

// toAny widens a typed event slice for [drainEvents].
func toAny[E any](evs []E) []any { // arch-test:bare-any-generic — a slice widener; E is only boxed.
	out := make([]any, len(evs))
	for i, e := range evs {
		out[i] = e
	}
	return out
}

// marshalJSON marshals a document's lines for a jsonb column; a failure is returned, never a panic.
func marshalJSON(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("purchase adapters: marshal: %w", err)
	}
	return b, nil
}

// datePtr maps an optional date to the driver's nullable date.
func datePtr(t *time.Time) pgtype.Date {
	if t == nil {
		return pgtype.Date{}
	}
	return pgconv.PgDate(*t)
}

// dateOrNil maps the driver's nullable date back to an optional date.
func dateOrNil(d pgtype.Date) *time.Time {
	if !d.Valid {
		return nil
	}
	t := pgconv.TimeFromPgDate(d)
	return &t
}

// textOrNil maps an empty string to NULL (an optional identifier column).
func textOrNil(s string) *string { return pgconv.ZeroToNil(s) }

// derefText maps a nullable text column to "".
func derefText(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// isUnique reports whether err is a Postgres 23505 on the named constraint or index ("" = any).
func isUnique(err error, name string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pg.SQLStateUniqueViolation {
		return false
	}
	return name == "" || pgErr.ConstraintName == name
}

// optionalID maps a nullable uuid column to its string, or "" for NULL.
func optionalID(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(u).String()
}

// marshalParties marshals the two sides of a document for their jsonb columns.
func marshalParties(p company.Parties) (seller, supplier []byte, err error) {
	if seller, err = marshalJSON(p.Seller); err != nil {
		return nil, nil, err
	}
	supplier, err = marshalJSON(p.Supplier)
	return seller, supplier, err
}

// partiesFrom reads the two sides of a document back.
func partiesFrom(seller, supplier []byte) (company.Parties, error) {
	var p company.Parties
	if err := json.Unmarshal(seller, &p.Seller); err != nil {
		return p, fmt.Errorf("seller: %w", err)
	}
	if err := json.Unmarshal(supplier, &p.Supplier); err != nil {
		return p, fmt.Errorf("supplier: %w", err)
	}
	return p, nil
}
