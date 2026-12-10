package command

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// RetryFileName is the file a retry names when its import's log line is not written yet (the line's
// chunk event is still on its way): the line a retry opens then reads it until the import's own chunks
// arrive (importlog.New, which a retry opens done).
const RetryFileName = "Import inbox"

// RetryRow retries one open row of the company's Import inbox: optionally with an edited payload
// (every member but a valid source key), at the version the caller read. May reports whether the
// caller may import a kind: a row of any other kind is not theirs (not found), and a child of such a
// kind stays waiting.
type RetryRow struct {
	TenantID tenant.ID
	Actor    bulkimport.Actor
	May      func(bulkimport.Kind) bool
	RowID    inbox.ID
	Version  int64
	Payload  *json.RawMessage
}

// RetryOutcome is what a retry did beyond its row. LeftOpen names the children whose landing another
// transaction raced (bulkimport.ErrConflict): their chunk rolled back to its savepoint, they stay open
// to retry, and the row's own fix committed.
type RetryOutcome struct {
	LeftOpen []inbox.ID
}

// RetryUnitOfWork is the retry's transaction: the tenant transaction, and a savepoint per child chunk
// inside it. Concrete implementation is *pg.Transactor.
type RetryUnitOfWork interface {
	pg.TenantUnitOfWork
	pg.Savepointer
}

// RetryRowHandler retries an inbox row, in one tenant transaction (ADR 0081):
//
//  1. it locks the row (not found, closed, or another version is refused) and applies the edit;
//  2. it lands the row through its kind's handler in retry mode (a [RowLander]) under the import that
//     held it;
//  3. it re-reads the row and settles it (pre-flight H7): a created, incomplete or already-there row
//     still open is resolved with its record (the kind's own claim resolves a keyed one already; a row
//     held without a key is resolved here), a row still to fix keeps the retry's reasons and the
//     parent it now waits for;
//  4. once the row is resolved, the rows waiting for it land the same way, and the rows waiting for
//     those, down the whole chain (suppliers, then products, then batches: the kinds' graph is at
//     most two levels deep), each kind only when the caller may import it. A level's children land at
//     most bulkimport.MaxRows to a landing, grouped by kind and import, each landing under its own
//     savepoint and settled in one statement.
//
// Each landing is its kind's handler run once, so every chunk of every kind and import touched emits
// its own retry chunk event, which the import log records. A key or a record another transaction took
// meanwhile (bulkimport.ErrConflict) fails the whole retry when it hits the row itself, and only its
// own chunk when it hits children ([RetryOutcome.LeftOpen]).
type RetryRowHandler struct {
	uow     RetryUnitOfWork
	rows    inbox.Repository
	log     importlog.Repository
	landers map[bulkimport.Kind]RowLander
	now     func() time.Time
}

// NewRetryRowHandler wires the handler; landers holds one [RowLander] for every per-row kind.
func NewRetryRowHandler(uow RetryUnitOfWork, rows inbox.Repository, log importlog.Repository,
	landers map[bulkimport.Kind]RowLander, now func() time.Time,
) RetryRowHandler {
	if uow == nil || rows == nil || log == nil || now == nil {
		panic("imports command: NewRetryRowHandler uow, inbox, log and now required")
	}
	for _, k := range bulkimport.Kinds() {
		if k.LandsPerRow() && landers[k] == nil {
			panic("imports command: NewRetryRowHandler needs a lander for " + string(k))
		}
	}
	return RetryRowHandler{uow: uow, rows: rows, log: log, landers: maps.Clone(landers), now: now}
}

// Handle retries the row. Errors: inbox.ErrNotFound (another company's row, a kind the caller may not
// import), inbox.ErrClosed, inbox.ErrVersionConflict, [ErrPayloadInvalid] (a [*PayloadError]), an
// *inbox.OpenTwinError (the edit repeats another open row), bulkimport.ErrConflict (a race on the row;
// nothing kept).
func (h RetryRowHandler) Handle(ctx context.Context, cmd RetryRow) (RetryOutcome, error) {
	var out RetryOutcome
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		out = RetryOutcome{}
		names := map[string]string{}
		row, err := h.edit(ctx, cmd)
		if err != nil {
			return err
		}
		rows := []*inbox.Row{row}
		landed, err := h.land(ctx, cmd, bulkimport.Kind(row.Kind()), row.ImportID(), rows, names)
		if err != nil {
			return err
		}
		keys, err := h.settle(ctx, cmd.TenantID, rows, landed)
		if err != nil || len(keys) == 0 {
			return err
		}
		out.LeftOpen, err = h.cascade(ctx, cmd, row.Kind(), keys, names)
		return err
	})
	if err != nil {
		return RetryOutcome{}, err
	}
	return out, nil
}

// edit locks the row, checks it may be retried and applies the edited payload; it answers the row as
// it now stands.
func (h RetryRowHandler) edit(ctx context.Context, cmd RetryRow) (*inbox.Row, error) {
	var out *inbox.Row
	err := h.rows.UpdateByID(ctx, cmd.TenantID, cmd.RowID, func(r *inbox.Row) (bool, error) {
		if err := mayChange(r, cmd.May, cmd.Version); err != nil {
			return false, err
		}
		out = r
		if cmd.Payload == nil {
			return false, nil
		}
		payload, fingerprint, key, err := editedPayload(r, *cmd.Payload)
		if err != nil {
			return false, err
		}
		return true, r.Edit(payload, fingerprint, key, h.now())
	})
	if err != nil {
		return nil, fmt.Errorf("retry inbox row: %w", err)
	}
	return out, nil
}

// mayChange refuses a change to a row the caller may not see (its kind is not theirs to import), a
// closed row, and a row whose version moved on since the caller read it.
func mayChange(r *inbox.Row, may func(bulkimport.Kind) bool, version int64) error {
	kind, ok := bulkimport.ParseKind(r.Kind())
	switch {
	case !ok || !kind.LandsPerRow() || may == nil || !may(kind):
		return inbox.ErrNotFound
	case r.Status() != inbox.StatusOpen:
		return fmt.Errorf("%w: %s", inbox.ErrClosed, r.Status())
	case int64(r.Version()) != version:
		return inbox.ErrVersionConflict
	}
	return nil
}

// editedPayload reads an edited payload: one JSON object, no U+0000 anywhere (no Postgres jsonb value
// holds it), and a source_key member that keeps the row's key, or, on a row held without one, names a
// key a ledger can hold ([bulkimport.SourceKeyCode]). It answers the canonical payload, its
// fingerprint and the key.
func editedPayload(r *inbox.Row, raw json.RawMessage) (payload, fingerprint []byte, key string, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if derr := dec.Decode(&obj); derr != nil || obj == nil || dec.More() {
		return nil, nil, "", &PayloadError{Field: FieldPayload, Code: bulkimport.CodeInvalid}
	}
	for _, f := range bulkimport.WithoutNUL(obj) { // the key's own U+0000 is SourceKeyCode's, below
		if f == bulkimport.FieldSourceKey {
			continue
		}
		if f = strings.ReplaceAll(f, "\x00", ""); f == "" { // an answer never quotes U+0000
			f = FieldPayload
		}
		return nil, nil, "", &PayloadError{Field: f, Code: bulkimport.CodeInvalidCharacters}
	}
	var keyed struct {
		Key *string `json:"source_key"`
	}
	if jerr := json.Unmarshal(raw, &keyed); jerr != nil {
		return nil, nil, "", &PayloadError{Field: bulkimport.FieldSourceKey, Code: bulkimport.CodeInvalid}
	}
	if keyed.Key != nil {
		key = *keyed.Key
	}
	switch {
	case r.SourceKey() != "" && key != r.SourceKey():
		return nil, nil, "", &PayloadError{Field: bulkimport.FieldSourceKey, Code: CodeNotEditable}
	case bulkimport.SourceKeyCode(key) != "":
		return nil, nil, "", &PayloadError{Field: bulkimport.FieldSourceKey, Code: bulkimport.SourceKeyCode(key)}
	}
	payload, fingerprint, err = canonicalPayload(raw)
	if err != nil {
		return nil, nil, "", &PayloadError{Field: FieldPayload, Code: bulkimport.CodeInvalid}
	}
	return payload, fingerprint, key, nil
}

// land lands rows, all of one kind and one import, through the kind's lander, and answers their
// outcomes in row order. names caches each import's file name for the call.
func (h RetryRowHandler) land(ctx context.Context, cmd RetryRow, kind bulkimport.Kind, importID string, rows []*inbox.Row,
	names map[string]string,
) ([]bulkimport.Landed, error) {
	imp, err := uuid.Parse(importID)
	if err != nil {
		return nil, fmt.Errorf("retry inbox row: import id: %w", err)
	}
	name, err := h.fileName(ctx, cmd.TenantID, importID, names)
	if err != nil {
		return nil, err
	}
	payloads := make([]json.RawMessage, len(rows))
	for i, r := range rows {
		payloads[i] = r.Payload()
	}
	landed, err := h.landers[kind].Land(ctx, LandRows{TenantID: cmd.TenantID, Actor: cmd.Actor, Kind: kind, ImportID: imp,
		FileName: name, Payloads: payloads})
	if err != nil {
		return nil, fmt.Errorf("retry inbox row: land %s: %w", kind, err)
	}
	if len(landed) != len(rows) {
		return nil, fmt.Errorf("retry inbox row: land %s: %d outcomes for %d rows", kind, len(landed), len(rows))
	}
	return landed, nil
}

// fileName is the file the import's log line names, or [RetryFileName] while the line is not written.
func (h RetryRowHandler) fileName(ctx context.Context, tenantID tenant.ID, importID string, names map[string]string) (string, error) {
	if n, ok := names[importID]; ok {
		return n, nil
	}
	e, err := h.log.GetByID(ctx, tenantID, importlog.ID(importID))
	switch {
	case errors.Is(err, importlog.ErrNotFound):
		names[importID] = RetryFileName
	case err != nil:
		return "", fmt.Errorf("retry inbox row: the import's log line: %w", err)
	default:
		names[importID] = e.FileName()
	}
	return names[importID], nil
}

// landedStates maps a landing's states to the inbox's resolved states.
var landedStates = map[bulkimport.State]inbox.Landed{
	bulkimport.StateCreated:      inbox.LandedCreated,
	bulkimport.StateIncomplete:   inbox.LandedIncomplete,
	bulkimport.StateAlreadyThere: inbox.LandedAlreadyThere,
}

// settle re-reads the landed rows (locked, one statement for the changed ones) and records each
// outcome (pre-flight H7): a row that landed and is still open resolves with its record (the claim of
// its key resolved a keyed row already; a row held without a key is never named by a claim); a row
// still to fix keeps the landing's reasons and parent. It answers the keys of the rows that landed
// (as they landed: a keyless row lands under its payload's key), the parents of the next level.
func (h RetryRowHandler) settle(ctx context.Context, tenantID tenant.ID, rows []*inbox.Row, landed []bulkimport.Landed) ([]string, error) {
	type outcome struct {
		l    bulkimport.Landed
		held bulkimport.Held
	}
	byID := make(map[inbox.ID]outcome, len(rows))
	ids := make([]inbox.ID, len(rows))
	var keys []string
	for i, r := range rows {
		l := landed[i]
		o := outcome{l: l}
		switch _, ok := landedStates[l.State]; {
		case ok:
			if l.SourceKey != "" {
				keys = append(keys, l.SourceKey)
			}
		case l.State == bulkimport.StateToFix:
			held, err := bulkimport.Held{SourceKey: l.SourceKey, Reasons: l.Reasons, WaitingFor: bulkimport.WaitingFor(l.Reasons)}.WithoutNUL()
			if err != nil {
				return nil, fmt.Errorf("retry inbox row: %w", err)
			}
			o.held = held
		default:
			return nil, fmt.Errorf("retry inbox row: a landing answered %q", l.State)
		}
		byID[r.ID()], ids[i] = o, r.ID()
	}
	now := h.now()
	err := h.rows.UpdateByIDs(ctx, tenantID, ids, func(r *inbox.Row) (bool, error) {
		o := byID[r.ID()]
		if r.Status() != inbox.StatusOpen {
			return false, nil // resolved by its key's claim
		}
		if state, ok := landedStates[o.l.State]; ok {
			return true, r.Resolve(o.l.ID, state, now)
		}
		return true, r.Recheck(inboxReasons(o.held.Reasons), inboxRef(o.held.WaitingFor), now)
	})
	if err != nil {
		return nil, fmt.Errorf("retry inbox row: settle: %w", err)
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

// parents are the landed keys of one kind whose waiting rows land next.
type parents struct {
	kind string
	keys []string
}

// cascade lands the open rows waiting for the landed parents, level by level down the chain, each
// kind only when the caller may import it. A child chunk raced by another transaction is left open
// (its savepoint rolled back) and answered; every other error fails the retry.
func (h RetryRowHandler) cascade(ctx context.Context, cmd RetryRow, kind string, keys []string, names map[string]string) ([]inbox.ID, error) {
	var left []inbox.ID
	seen := map[inbox.Ref]bool{}
	level := []parents{fresh(seen, kind, keys)}
	for len(level) > 0 {
		next := map[string][]string{}
		for _, p := range level {
			for keyChunk := range slices.Chunk(p.keys, bulkimport.MaxRows) {
				raced, err := h.landChildren(ctx, cmd, p.kind, keyChunk, names, next)
				if err != nil {
					return nil, err
				}
				left = append(left, raced...)
			}
		}
		level = level[:0]
		for _, k := range slices.Sorted(maps.Keys(next)) {
			if p := fresh(seen, k, next[k]); len(p.keys) > 0 {
				level = append(level, p)
			}
		}
	}
	return left, nil
}

// fresh is the parents of kind among keys not landed before in this retry (a guard: the kinds' graph
// has no cycle).
func fresh(seen map[inbox.Ref]bool, kind string, keys []string) parents {
	p := parents{kind: kind}
	for _, k := range keys {
		if ref := (inbox.Ref{Kind: kind, SourceKey: k}); !seen[ref] {
			seen[ref] = true
			p.keys = append(p.keys, k)
		}
	}
	return p
}

// landChildren lands the open rows waiting for keys of kind, at most bulkimport.MaxRows to a landing
// per kind and import (in kind, then import order), each under its own savepoint, and adds the keys
// that landed to next. It answers the rows of the chunks another transaction raced.
func (h RetryRowHandler) landChildren(ctx context.Context, cmd RetryRow, kind string, keys []string, names map[string]string,
	next map[string][]string,
) ([]inbox.ID, error) {
	children, err := h.rows.ListOpenWaitingOn(ctx, cmd.TenantID, kind, keys)
	if err != nil {
		return nil, fmt.Errorf("retry inbox row: children: %w", err)
	}
	type group struct{ kind, importID string }
	groups := map[group][]*inbox.Row{}
	for _, c := range children {
		ck, ok := bulkimport.ParseKind(c.Kind())
		if ok && ck.LandsPerRow() && cmd.May(ck) {
			g := group{c.Kind(), c.ImportID()}
			groups[g] = append(groups[g], c)
		}
	}
	order := slices.SortedFunc(maps.Keys(groups), func(a, b group) int {
		return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.importID, b.importID))
	})
	var raced []inbox.ID
	for _, g := range order {
		for chunk := range slices.Chunk(groups[g], bulkimport.MaxRows) {
			var landedKeys []string
			err := h.uow.WithinSavepoint(ctx, func(ctx context.Context) error {
				landed, err := h.land(ctx, cmd, bulkimport.Kind(g.kind), g.importID, chunk, names)
				if err != nil {
					return err
				}
				landedKeys, err = h.settle(ctx, cmd.TenantID, chunk, landed)
				return err
			})
			switch {
			case errors.Is(err, bulkimport.ErrConflict):
				for _, c := range chunk {
					raced = append(raced, c.ID())
				}
			case err != nil:
				return nil, err
			default:
				next[g.kind] = append(next[g.kind], landedKeys...)
			}
		}
	}
	return raced, nil
}
