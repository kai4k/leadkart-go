package bulkimport

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// ChunkIn is one chunk of a per-row kind into TenantID by Actor: the rows to land (Request), or, with
// Retry, the held rows to read and land under their own import (Request then carries none).
type ChunkIn[R any] struct { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	TenantID  string
	Actor     Actor
	Request   LandingRequest[R]
	CommandID uuid.UUID
	Retry     *RetryOf
	// Released marks a retry the inbox released (a parent landed): a row that went stale meanwhile is skipped,
	// told to OnStale, and the rest lands; without it one stale row refuses the whole retry (the route's rule).
	Released bool
	OnStale  func(row RowRef, cause error)
}

// ChunkSteps is what a per-row kind brings to [RunChunk]: its transaction and held-row reader, a dry run
// (reads only: every row's outcome), the write of a chunk (in the transaction on ctx; retry is nil for a
// first landing) and the mapping of what two commits racing for one record or key raise.
type ChunkSteps[R any] struct { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	Kind Kind
	// InTenantTx runs fn in one transaction of the company.
	InTenantTx func(ctx context.Context, tenantID string, fn func(ctx context.Context) error) error
	// Read reads one held row of the company from the Import inbox.
	Read func(ctx context.Context, tenantID string, rowID uuid.UUID) (HeldRowView, error)
	Dry  func(ctx context.Context, req LandingRequest[R]) ([]Landed, error)
	Land func(ctx context.Context, req LandingRequest[R], retry *RetryOf) ([]Landed, error)
	// Conflict answers err as [ErrConflict] when it is the kind's own "key or record taken" error; nil
	// leaves every error as it is.
	Conflict func(err error) bool
}

// RunChunk is the shape every per-row kind lands a chunk in (ADR 0081): a retry (the rows read through the
// inbox, landed in the handler's own transaction), a dry run (reads only) or a commit (one tenant
// transaction). A commit without a command id is [ErrCommandIDRequired]; what two commits racing for one
// record or key raise is [ErrConflict].
func RunChunk[R any](ctx context.Context, s ChunkSteps[R], in ChunkIn[R]) (LandingResult, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	if in.Retry != nil {
		return retryChunk(ctx, s, in)
	}
	if err := CheckStart(Start{Actor: in.Actor, ImportID: in.Request.ImportID, DryRun: in.Request.DryRun, CommandID: in.CommandID}); err != nil {
		return LandingResult{}, fmt.Errorf("import %s: %w", s.Kind, err)
	}
	var out []Landed
	var err error
	if in.Request.DryRun {
		out, err = s.Dry(ctx, in.Request)
		ForDryRun(out)
	} else {
		err = s.InTenantTx(ctx, in.TenantID, func(ctx context.Context) error {
			var lerr error
			out, lerr = s.Land(ctx, in.Request, nil)
			return lerr
		})
	}
	if err = asConflict(s, err); err != nil {
		return LandingResult{}, err
	}
	return LandingResult{ImportID: in.Request.ImportID, Rows: out}, nil
}

// retryChunk lands the held rows in.Retry names, under the import that held them (design §4.2.3): each row
// is read through the inbox's query and refused when it is missing, closed, of another version or no row of
// the kind; the payloads are the rows, landed as one retry chunk in the handler's own transaction.
func retryChunk[R any](ctx context.Context, s ChunkSteps[R], in ChunkIn[R]) (LandingResult, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	if err := completeness.CheckAuthor(AuthorOf(in.Actor), in.Actor.OperatorPersonID); err != nil {
		return LandingResult{}, fmt.Errorf("import %s: %w", s.Kind, err)
	}
	held, err := readRetryRows(ctx, s, in)
	if err != nil {
		return LandingResult{}, fmt.Errorf("import %s: retry: %w", s.Kind, err)
	}
	if len(held.Rows) == 0 { // every released row went stale: nothing to land, no chunk to record
		return LandingResult{Skipped: held.Skipped}, nil
	}
	req := LandingRequest[R]{ImportID: held.ImportID, Rows: held.Rows}
	retry := *in.Retry
	retry.Rows = held.Refs
	var out []Landed
	err = s.InTenantTx(ctx, in.TenantID, func(ctx context.Context) error {
		var lerr error
		out, lerr = s.Land(ctx, req, &retry)
		return lerr
	})
	if err = asConflict(s, err); err != nil {
		return LandingResult{}, err
	}
	return LandingResult{ImportID: req.ImportID, Rows: out, Skipped: held.Skipped}, nil
}

// asConflict maps what two commits racing for one record or key raise to the bulk contract's conflict.
func asConflict[R any](s ChunkSteps[R], err error) error { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	if err != nil && s.Conflict != nil && s.Conflict(err) {
		return fmt.Errorf("import %s: %w", s.Kind, ErrConflict)
	}
	return err
}

// AuthorOf is the importing member as text, empty for an operator.
func AuthorOf(a Actor) string {
	if a.MembershipID == uuid.Nil {
		return ""
	}
	return a.MembershipID.String()
}

// readRetryRows reads the held rows of a retry through [ReadHeldRows]: all or nothing, the route's rule. A
// released retry (in.Released) reads them with [ReadReleasedRows] instead, within the release's own
// cascade: a row gone stale since (closed, edited, no longer a row) is skipped and told to in.OnStale, and
// the rest lands; a row that is not the release's to land fails the release.
func readRetryRows[R any](ctx context.Context, s ChunkSteps[R], in ChunkIn[R]) (HeldRows[R], error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded into.
	read := func(ctx context.Context, id uuid.UUID) (HeldRowView, error) {
		return s.Read(ctx, in.TenantID, id)
	}
	if !in.Released {
		return ReadHeldRows[R](ctx, read, s.Kind, in.Retry.Rows)
	}
	rows, err := ReadReleasedRows[R](ctx, read, s.Kind, in.Retry.CascadeKinds, in.Retry.Rows)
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

// StorableKeys is keys without the ones no record can hold (blank, over-long, holding U+0000): such a key
// is its row's own problem ([Triage]), and the database must never be asked for it.
func StorableKeys(keys []string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if SourceKeyCode(k) == "" {
			out = append(out, k)
		}
	}
	return out
}

// ChoiceKey is a cell in the form a choice is compared in: letters only, lower case ("Third party",
// "third-party" and "THIRDPARTY" are one key).
func ChoiceKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// BatchEvents merges the events of one write that share a batch: key answers an event's batch (false: the
// event stands alone) and merge folds a later event of the batch into the first, which owns its items, so
// merge may append in place. The merged event takes the place of the batch's first; every other event keeps
// its position (design 2026-12-12 §4.8).
func BatchEvents[E any, K comparable](evs []E, key func(E) (K, bool), merge func(first, later E) E) []E { // arch-test:bare-any-generic — E is a module's integration event; it is only carried.
	out := make([]E, 0, len(evs))
	at := map[K]int{} // the batch's index in out
	for _, ev := range evs {
		k, ok := key(ev)
		if !ok {
			out = append(out, ev)
			continue
		}
		if i, seen := at[k]; seen {
			out[i] = merge(out[i], ev)
			continue
		}
		at[k] = len(out)
		out = append(out, ev)
	}
	return out
}
