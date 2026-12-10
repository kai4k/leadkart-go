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

// RetryRowHandler retries an inbox row, in one tenant transaction (ADR 0081):
//
//  1. it locks the row (not found, closed, or another version is refused) and applies the edit;
//  2. it lands the row through its kind's handler in retry mode (a [RowLander]) under the import that
//     held it;
//  3. a created or incomplete row is resolved by the kind's own ledger claim (pre-flight H7: nothing
//     resolves it twice); an already-there row is resolved here with the record its key landed; a row
//     still to fix keeps the retry's reasons and the parent it now waits for;
//  4. once the row is resolved, its open children (the rows waiting for its kind and key) are landed
//     the same way, one landing per kind and import, each kind only when the caller may import it.
//
// Each landing is its kind's handler run once, so every kind and import touched emits its own retry
// chunk event, which the import log records. A key or a record another transaction took meanwhile
// (bulkimport.ErrConflict) rolls the whole retry back.
type RetryRowHandler struct {
	uow     pg.TenantUnitOfWork
	rows    inbox.Repository
	log     importlog.Repository
	landers map[bulkimport.Kind]RowLander
	now     func() time.Time
}

// NewRetryRowHandler wires the handler; landers holds one [RowLander] for every per-row kind.
func NewRetryRowHandler(uow pg.TenantUnitOfWork, rows inbox.Repository, log importlog.Repository,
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
// import), inbox.ErrClosed, inbox.ErrVersionConflict, [ErrPayloadInvalid] (a [*PayloadError]),
// inbox.ErrOpenTwin (the edit repeats another open row), bulkimport.ErrConflict (a race; nothing kept).
func (h RetryRowHandler) Handle(ctx context.Context, cmd RetryRow) error {
	return h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		names := map[string]string{}
		row, err := h.edit(ctx, cmd)
		if err != nil {
			return err
		}
		landed, err := h.land(ctx, cmd, bulkimport.Kind(row.Kind()), row.ImportID(), []*inbox.Row{row}, names)
		if err != nil {
			return err
		}
		resolved, err := h.settle(ctx, cmd.TenantID, row.ID(), landed[0])
		if err != nil || !resolved || row.SourceKey() == "" {
			return err
		}
		return h.unlockChildren(ctx, cmd, inbox.Ref{Kind: row.Kind(), SourceKey: row.SourceKey()}, names)
	})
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

// settle records a landed row's outcome on its inbox row and reports whether the row is resolved. A
// created or incomplete row was resolved by its kind's claim; an already-there row resolves with the
// record its key landed; a row still to fix keeps the landing's reasons and parent. A row a sibling's
// claim resolved meanwhile (a twin of the same key) is left as it is.
func (h RetryRowHandler) settle(ctx context.Context, tenantID tenant.ID, id inbox.ID, l bulkimport.Landed) (bool, error) {
	switch l.State {
	case bulkimport.StateCreated, bulkimport.StateIncomplete:
		return true, nil
	case bulkimport.StateAlreadyThere, bulkimport.StateToFix:
	default:
		return false, fmt.Errorf("retry inbox row: a landing answered %q", l.State)
	}
	held, err := bulkimport.Held{SourceKey: l.SourceKey, Reasons: l.Reasons, WaitingFor: bulkimport.WaitingFor(l.Reasons)}.WithoutNUL()
	if err != nil {
		return false, fmt.Errorf("retry inbox row: %w", err)
	}
	now := h.now()
	err = h.rows.UpdateByID(ctx, tenantID, id, func(r *inbox.Row) (bool, error) {
		if r.Status() != inbox.StatusOpen {
			return false, nil
		}
		if l.State == bulkimport.StateAlreadyThere {
			return true, r.Resolve(l.ID, inbox.LandedAlreadyThere, now)
		}
		return true, r.Recheck(inboxReasons(held.Reasons), inboxRef(held.WaitingFor), now)
	})
	if err != nil {
		return false, fmt.Errorf("retry inbox row: settle: %w", err)
	}
	return l.State == bulkimport.StateAlreadyThere, nil
}

// unlockChildren lands the open rows waiting for parent, one landing per kind and import (in kind,
// then import order), each kind only when the caller may import it.
func (h RetryRowHandler) unlockChildren(ctx context.Context, cmd RetryRow, parent inbox.Ref, names map[string]string) error {
	children, err := h.rows.ListOpenWaitingOn(ctx, cmd.TenantID, parent)
	if err != nil {
		return fmt.Errorf("retry inbox row: children: %w", err)
	}
	type group struct{ kind, importID string }
	groups := map[group][]*inbox.Row{}
	for _, c := range children {
		kind, ok := bulkimport.ParseKind(c.Kind())
		if ok && kind.LandsPerRow() && cmd.May(kind) {
			g := group{c.Kind(), c.ImportID()}
			groups[g] = append(groups[g], c)
		}
	}
	order := make([]group, 0, len(groups))
	for g := range groups {
		order = append(order, g)
	}
	slices.SortFunc(order, func(a, b group) int {
		return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.importID, b.importID))
	})
	for _, g := range order {
		rows := groups[g]
		landed, err := h.land(ctx, cmd, bulkimport.Kind(g.kind), g.importID, rows, names)
		if err != nil {
			return err
		}
		for i, r := range rows {
			if _, err := h.settle(ctx, cmd.TenantID, r.ID(), landed[i]); err != nil {
				return err
			}
		}
	}
	return nil
}
