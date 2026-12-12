package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// chunkIn is one chunk of a per-row kind into TenantID by Actor: the rows to land (Request), or, with
// Retry, the held rows to read and land under their own import (Request then carries none).
type chunkIn[R any] struct { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[R]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	// Released marks a retry the inbox released (a parent landed): a row that went stale meanwhile is skipped,
	// told to OnStale, and the rest lands; without it one stale row refuses the whole retry (the route's rule).
	Released bool
	OnStale  func(row bulkimport.RowRef, cause error)
}

// chunkSteps is what a per-row kind brings to [runChunk]: its transaction and held-row reader, a dry run
// (reads only: every row's outcome) and the write of a chunk (in the transaction on ctx; retry is nil for
// a first landing).
type chunkSteps[R any] struct { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	kind bulkimport.Kind
	uow  pg.TenantUnitOfWork
	held HeldRowReader
	dry  func(ctx context.Context, req bulkimport.LandingRequest[R]) ([]bulkimport.Landed, error)
	land func(ctx context.Context, req bulkimport.LandingRequest[R], retry *bulkimport.RetryOf) ([]bulkimport.Landed, error)
}

// runChunk is the shape every per-row kind lands a chunk in (ADR 0081): a retry (the rows read through
// the inbox, landed in the handler's own transaction), a dry run (reads only) or a commit (one tenant
// transaction). A commit without a command id is [bulkimport.ErrCommandIDRequired]; what two commits
// racing for one record or key raise is [bulkimport.ErrConflict] ([asConflict]).
func runChunk[R any](ctx context.Context, s chunkSteps[R], in chunkIn[R]) (bulkimport.LandingResult, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	if in.Retry != nil {
		return retryChunk(ctx, s, in)
	}
	if err := bulkimport.CheckStart(bulkimport.Start{Actor: in.Actor,
		ImportID: in.Request.ImportID, DryRun: in.Request.DryRun, CommandID: in.CommandID}); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import %s: %w", s.kind, err)
	}
	var out []bulkimport.Landed
	var err error
	if in.Request.DryRun {
		out, err = s.dry(ctx, in.Request)
		bulkimport.ForDryRun(out)
	} else {
		err = s.uow.WithinTenantTx(ctx, in.TenantID.String(), func(ctx context.Context) error {
			var lerr error
			out, lerr = s.land(ctx, in.Request, nil)
			return lerr
		})
	}
	if err = asConflict(s.kind, err); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: in.Request.ImportID, Rows: out}, nil
}

// retryChunk lands the held rows in.Retry names, under the import that held them (design §4.2.3): each row
// is read through the inbox's query and refused when it is missing, closed, of another version or no row of
// the kind; the payloads are the rows, landed as one retry chunk in the handler's own transaction.
func retryChunk[R any](ctx context.Context, s chunkSteps[R], in chunkIn[R]) (bulkimport.LandingResult, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	if err := completeness.CheckAuthor(authorOf(in.Actor), in.Actor.OperatorPersonID); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import %s: %w", s.kind, err)
	}
	held, err := readRetryRows[R](ctx, s.held, in, s.kind)
	if err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import %s: retry: %w", s.kind, err)
	}
	if len(held.Rows) == 0 { // every released row went stale: nothing to land, no chunk to record
		return bulkimport.LandingResult{}, nil
	}
	req := bulkimport.LandingRequest[R]{ImportID: held.ImportID, Rows: held.Rows}
	retry := *in.Retry
	retry.Rows = held.Refs
	var out []bulkimport.Landed
	err = s.uow.WithinTenantTx(ctx, in.TenantID.String(), func(ctx context.Context) error {
		var lerr error
		out, lerr = s.land(ctx, req, &retry)
		return lerr
	})
	if err = asConflict(s.kind, err); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: req.ImportID, Rows: out}, nil
}

// asConflict maps what two commits racing for one record or key raise to the bulk contract's conflict.
func asConflict(kind bulkimport.Kind, err error) error {
	if errors.Is(err, supplier.ErrGSTINTaken) || errors.Is(err, supplier.ErrSourceKeyTaken) ||
		errors.Is(err, openingpayable.ErrSourceKeyTaken) || errors.Is(err, openingpayable.ErrDuplicate) {
		return fmt.Errorf("import %s: %w", kind, bulkimport.ErrConflict)
	}
	return err
}

// authorOf is the importing member as text, empty for an operator.
func authorOf(a bulkimport.Actor) string {
	if a.MembershipID == uuid.Nil {
		return ""
	}
	return a.MembershipID.String()
}

// readRetryRows reads the held rows of a retry through the kernel (bulkimport.ReadHeldRows): all or nothing,
// the route's rule. A released retry (in.Released) reads them with bulkimport.ReadReleasedRows instead, within
// the release's own cascade: a row gone stale since (closed, edited, no longer a row) is skipped and told to
// in.OnStale, and the rest lands; a row that is not the release's to land fails the release.
func readRetryRows[R any](ctx context.Context, held HeldRowReader, in chunkIn[R], kind bulkimport.Kind) (bulkimport.HeldRows[R], error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded into.
	read := func(ctx context.Context, id uuid.UUID) (bulkimport.HeldRowView, error) {
		return held.HeldRow(ctx, in.TenantID, id)
	}
	if !in.Released {
		return bulkimport.ReadHeldRows[R](ctx, read, kind, in.Retry.Rows)
	}
	rows, err := bulkimport.ReadReleasedRows[R](ctx, read, kind, in.Retry.CascadeKinds, in.Retry.Rows)
	if err != nil {
		return rows, err
	}
	for _, sk := range rows.Skipped {
		if in.OnStale != nil {
			in.OnStale(sk.Ref, sk.Reason)
		}
	}
	return rows, nil
}

// chunkIDs parses the company and the records a chunk made, as its event names them; what names the
// records in the error.
func chunkIDs(tenantID tenant.ID, what string, ids []string) (uuid.UUID, []uuid.UUID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("tenant id: %w", err)
	}
	out := make([]uuid.UUID, 0, len(ids))
	for _, s := range ids {
		id, err := uuid.Parse(s)
		if err != nil {
			return uuid.Nil, nil, fmt.Errorf("%s %q: %w", what, s, err)
		}
		out = append(out, id)
	}
	return tid, out, nil
}

// storableKeys is keys without the ones no record can hold (blank, over-long, holding U+0000): such a key
// is its row's own problem (bulkimport.Triage), and the database must never be asked for it.
func storableKeys(keys []string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if bulkimport.SourceKeyCode(k) == "" {
			out = append(out, k)
		}
	}
	return out
}
