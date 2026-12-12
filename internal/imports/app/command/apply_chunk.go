package command

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

// ApplyChunk is one delivered chunk event of a per-row kind, for the inbox projection.
type ApplyChunk struct {
	TenantID tenant.ID
	Kind     bulkimport.Kind
	Facts    bulkimport.ChunkFacts
}

// ApplyChunkHandler is the Import inbox's projection of a chunk event (design 2026-12-12 §4.2.3). Its
// steps are, in order:
//
//  1. a chunk already in the chunk ledger is a no-op (the log and the inbox advance together);
//  2. the claims join the claimed-keys read model, and resolve the open rows of their keys;
//  3. the holds are added, resolved as already there when their key is claimed (by an earlier chunk's
//     claim; a key the chunk itself claims is a duplicate in the workbook and stays open), else refreshing their open twin, else added open;
//  4. a retried row still to fix gets its new reasons, only at the version the retry read;
//  5. a retry's claims release the open rows waiting for them, of the cascade kinds, in groups of at
//     most [bulkimport.MaxRows], as imports.held_rows_released.v1 in the same transaction.
//
// It holds no business validation, only idempotent writes (insert-if-absent, a resolve that is a
// no-op on a closed row, a version-guarded update), so a well-formed event is never refused. It runs
// in the caller's tenant transaction, the one that also records the chunk on the import log: the
// adapters join it.
type ApplyChunkHandler struct {
	chunks  importlog.ChunkLedger
	claimed ClaimedKeys
	rows    inbox.Repository
	outbox  OutboxEnqueuer
	now     func() time.Time
	log     *slog.Logger
}

// NewApplyChunkHandler wires the handler.
func NewApplyChunkHandler(chunks importlog.ChunkLedger, claimed ClaimedKeys, rows inbox.Repository, outbox OutboxEnqueuer,
	now func() time.Time, log *slog.Logger) ApplyChunkHandler {
	if chunks == nil || claimed == nil || rows == nil || outbox == nil || now == nil || log == nil {
		panic("imports command: NewApplyChunkHandler chunks, claimed, inbox, outbox, now and log required")
	}
	return ApplyChunkHandler{chunks: chunks, claimed: claimed, rows: rows, outbox: outbox, now: now, log: log}
}

// Handle applies the chunk once. A kind that does not land per row (users) has nothing to project. A
// chunk the projection cannot read (no tenant, import or chunk id, a claim with no key or record) is
// [ErrMalformedChunk]. It answers how many of the chunk's held rows are new to the inbox (a row whose
// open twin the inbox holds already refreshes the twin and is not new); the import log counts those as
// the chunk's failed rows, so its failed count never exceeds what the inbox holds. 0 for a chunk that
// was applied before.
func (h ApplyChunkHandler) Handle(ctx context.Context, cmd ApplyChunk) (int, error) {
	f := cmd.Facts
	if !cmd.Kind.LandsPerRow() {
		return 0, nil
	}
	if cmd.TenantID.IsZero() || f.ImportID == uuid.Nil || f.ChunkID == uuid.Nil {
		return 0, fmt.Errorf("%w: tenant, import and chunk ids required", ErrMalformedChunk)
	}
	done, err := h.chunks.ExistsChunk(ctx, cmd.TenantID, f.ChunkID.String())
	if err != nil || done {
		return 0, err
	}
	now := h.now()
	if err := h.claim(ctx, cmd, now); err != nil {
		return 0, err
	}
	held, err := h.hold(ctx, cmd, now)
	if err != nil {
		return 0, err
	}
	if err := h.recheck(ctx, cmd, now); err != nil {
		return 0, err
	}
	return held, h.cascade(ctx, cmd, now)
}

// claim adds the claims to the read model and resolves the open rows of their keys with their records,
// created or incomplete as the claim says. A commit's claim does not say which payload landed, so every
// open row of the key resolves so; a retry knows its row, and the other open rows of the key were there
// already.
func (h ApplyChunkHandler) claim(ctx context.Context, cmd ApplyChunk, now time.Time) error {
	claims := cmd.Facts.Claims
	if len(claims) == 0 {
		return nil
	}
	byKey := make(map[string]bulkimport.Claim, len(claims))
	landed := make(map[inbox.ID]bool, len(cmd.Facts.Retried)) // a retry's rows that landed: the others of their key were there already
	for _, rr := range cmd.Facts.Retried {
		if rr.State != bulkimport.StateToFix {
			landed[inbox.ID(rr.RowID.String())] = true
		}
	}
	for _, c := range claims {
		if strings.TrimSpace(c.SourceKey) == "" || c.RecordID == "" {
			return fmt.Errorf("%w: a claim names its key and record", ErrMalformedChunk)
		}
		if _, err := uuid.Parse(c.RecordID); err != nil {
			return fmt.Errorf("%w: a claim's record id is a UUID: %w", ErrMalformedChunk, err)
		}
		byKey[c.SourceKey] = c
	}
	if err := h.claimed.AddMissing(ctx, cmd.TenantID, cmd.Kind, claims); err != nil {
		return fmt.Errorf("apply chunk: add claimed keys: %w", err)
	}
	err := h.rows.UpdateOpenByKeys(ctx, cmd.TenantID, string(cmd.Kind), slices.Sorted(maps.Keys(byKey)), func(r *inbox.Row) (bool, error) {
		c := byKey[r.SourceKey()]
		state := inbox.LandedCreated
		if c.Incomplete {
			state = inbox.LandedIncomplete
		}
		if cmd.Facts.Retry && len(landed) > 0 && !landed[r.ID()] {
			state = inbox.LandedAlreadyThere // another open row of the key than the one the retry landed
		}
		return true, r.Resolve(c.RecordID, state, now)
	})
	if err != nil {
		return fmt.Errorf("apply chunk: resolve held rows: %w", err)
	}
	return nil
}

// hold adds the chunk's to-fix rows: resolved as already there when their key is claimed, refreshing
// their open twin, else open.
func (h ApplyChunkHandler) hold(ctx context.Context, cmd ApplyChunk, now time.Time) (int, error) {
	if len(cmd.Facts.Holds) == 0 {
		return 0, nil
	}
	by := logActor(cmd.Facts.ActorMembershipID, cmd.Facts.OperatorPersonID)
	rows, err := h.heldRows(cmd, by, now)
	if err != nil {
		return 0, err
	}
	keys := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.SourceKey() != "" {
			keys = append(keys, r.SourceKey())
		}
	}
	claimed, err := h.claimed.ListByKeys(ctx, cmd.TenantID, cmd.Kind, keys)
	if err != nil {
		return 0, fmt.Errorf("apply chunk: list claimed keys: %w", err)
	}
	own := make(map[string]bool, len(cmd.Facts.Claims)) // the chunk's own claims: a hold of such a key is a duplicate in the workbook
	for _, c := range cmd.Facts.Claims {
		own[c.SourceKey] = true
	}
	var open, resolved []*inbox.Row
	for _, r := range rows {
		record, ok := claimed[r.SourceKey()]
		if !ok || r.SourceKey() == "" || own[r.SourceKey()] || isDuplicateInWorkbook(r) {
			open = append(open, r)
			continue
		}
		if err := r.Resolve(record, inbox.LandedAlreadyThere, now); err != nil {
			return 0, fmt.Errorf("apply chunk: hold: %w", err)
		}
		resolved = append(resolved, r)
	}
	added, err := holdOpen(ctx, h.rows, cmd.TenantID, open, resolved, now)
	if err != nil {
		return 0, fmt.Errorf("apply chunk: %w", err)
	}
	return added, nil
}

// isDuplicateInWorkbook reports whether the row was held as a second row of a key its workbook repeats:
// it is never the row whose record landed, so a claim of the key does not resolve it, and a re-run of the
// workbook refreshes its open twin.
func isDuplicateInWorkbook(r *inbox.Row) bool {
	return slices.ContainsFunc(r.Reasons(), func(x inbox.Reason) bool { return x.Code == bulkimport.CodeDuplicateInWorkbook })
}

// holdAttempts bounds how often [holdOpen] re-places holds whose twin changed under it.
const holdAttempts = 3

// holdOpen places held rows: each of open refreshes its open twin when the inbox has one (the new
// hold's reasons and parent, its import the last to hold it), else is added; add holds rows resolved
// already. A row another hold added meanwhile (the open-twin index kept that row, and wrote none of
// ours) refreshes it in turn. A twin that closed or was edited between the read and the lock is no
// twin of the hold any more (a dismissed or edited row must not take its reasons), so the hold is
// placed again: every to-fix row reaches the inbox. It answers how many rows it added: the rows new to
// the inbox.
func holdOpen(ctx context.Context, repo inbox.Repository, tenantID tenant.ID, open, add []*inbox.Row, now time.Time) (int, error) {
	total := 0
	for attempt := 0; len(open) > 0 || len(add) > 0; attempt++ {
		added, missed, err := placeHolds(ctx, repo, tenantID, open, add, now)
		if err != nil {
			return 0, err
		}
		total += added
		if len(missed) == 0 {
			return total, nil
		}
		if attempt+1 >= holdAttempts {
			return 0, fmt.Errorf("%d held rows keep losing their twin to concurrent edits", len(missed))
		}
		open, add = missed, nil
	}
	return total, nil
}

// placeHolds is one pass of [holdOpen]; it answers the rows it added and the holds whose twin changed
// under the lock.
func placeHolds(ctx context.Context, repo inbox.Repository, tenantID tenant.ID, open, add []*inbox.Row, now time.Time) (int, []*inbox.Row, error) {
	twins, err := repo.ListOpenTwins(ctx, tenantID, open)
	if err != nil {
		return 0, nil, fmt.Errorf("list open twins: %w", err)
	}
	var fresh []*inbox.Row
	again := map[inbox.ID]*inbox.Row{} // twin id → the hold that refreshes it
	for _, r := range open {
		if t := twinOf(twins, r); t != nil {
			again[t.ID()] = r
			continue
		}
		fresh = append(fresh, r)
	}
	added, err := repo.AddMany(ctx, append(add, fresh...)...)
	if err != nil {
		return 0, nil, fmt.Errorf("add held rows: %w", err)
	}
	if added < len(add)+len(fresh) {
		raced, err := repo.ListOpenTwins(ctx, tenantID, fresh)
		if err != nil {
			return 0, nil, fmt.Errorf("list open twins: %w", err)
		}
		for _, r := range fresh {
			if t := twinOf(raced, r); t != nil && t.ID() != r.ID() {
				again[t.ID()] = r
			}
		}
	}
	var missed []*inbox.Row
	err = repo.UpdateByIDs(ctx, tenantID, slices.Collect(maps.Keys(again)), func(t *inbox.Row) (bool, error) {
		held := again[t.ID()]
		if held == nil {
			return false, nil
		}
		if t.Status() != inbox.StatusOpen || !bytes.Equal(t.Fingerprint(), held.Fingerprint()) {
			missed = append(missed, held)
			return false, nil
		}
		return true, t.HeldAgain(held.LastImportID(), held.Reasons(), held.WaitingFor(), now)
	})
	if err != nil {
		return 0, nil, fmt.Errorf("refresh twins: %w", err)
	}
	return added, missed, nil
}

// heldRows builds the chunk's to-fix rows, an identical row twice held once. The key a row is held
// under is empty when the key itself is the problem.
func (h ApplyChunkHandler) heldRows(cmd ApplyChunk, by importlog.Actor, now time.Time) ([]*inbox.Row, error) {
	rows := make([]*inbox.Row, 0, len(cmd.Facts.Holds))
	seen := make(map[string]bool, len(cmd.Facts.Holds))
	for _, held := range cmd.Facts.Holds {
		held, err := held.WithoutNUL() // no Postgres text or jsonb value holds U+0000
		if err != nil {
			return nil, fmt.Errorf("%w: hold: %w", ErrMalformedChunk, err)
		}
		payload, fingerprint, err := canonicalPayload(held.Payload)
		if err != nil {
			return nil, fmt.Errorf("%w: hold: %w", ErrMalformedChunk, err)
		}
		r, err := inbox.NewRow(inbox.NewRowInput{ID: heldRowID(cmd.Facts.ChunkID, cmd.Kind, heldKey(held.SourceKey), fingerprint), TenantID: cmd.TenantID, ImportID: cmd.Facts.ImportID.String(),
			Kind: string(cmd.Kind), SourceKey: heldKey(held.SourceKey), Payload: payload, Fingerprint: fingerprint,
			Reasons: inboxReasons(held.Reasons), WaitingFor: inboxRef(held.WaitingFor), Actor: by, Now: now})
		if err != nil {
			return nil, fmt.Errorf("%w: hold: %w", ErrMalformedChunk, err)
		}
		if id := r.SourceKey() + "\x00" + string(r.Fingerprint()); !seen[id] {
			seen[id] = true
			rows = append(rows, r)
		}
	}
	return rows, nil
}

// twinOf is the stored open row that is r's twin (same key and fingerprint; one chunk is one kind).
func twinOf(twins []*inbox.Row, r *inbox.Row) *inbox.Row {
	for _, t := range twins {
		if t.SourceKey() == r.SourceKey() && bytes.Equal(t.Fingerprint(), r.Fingerprint()) {
			return t
		}
	}
	return nil
}

// heldKey is the key a row is held under: "" when the key itself is to fix ([bulkimport.SourceKeyCode]).
func heldKey(key string) string {
	if bulkimport.SourceKeyCode(key) != "" {
		return ""
	}
	return key
}

// recheck gives the retried rows that are still to fix their new reasons, each only at the version the
// retry read: a later edit, dismissal or claim won otherwise, and the row is left as it is.
func (h ApplyChunkHandler) recheck(ctx context.Context, cmd ApplyChunk, now time.Time) error {
	retried := make(map[inbox.ID]bulkimport.RetriedRow)
	var ids []inbox.ID
	for _, r := range cmd.Facts.Retried {
		if r.State != bulkimport.StateToFix {
			continue // landed: its claim, in this chunk or an earlier one, resolved it
		}
		id := inbox.ID(r.RowID.String())
		retried[id] = r
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	err := h.rows.UpdateByIDs(ctx, cmd.TenantID, ids, func(row *inbox.Row) (bool, error) {
		r := retried[row.ID()]
		if row.Status() != inbox.StatusOpen || int64(row.Version()) != r.Version {
			h.log.WarnContext(ctx, "imports: retried row changed since the retry read it; left as it is",
				"tenant_id", cmd.TenantID.String(), "row_id", row.ID().String(), "status", string(row.Status()),
				"version", row.Version(), "retry_version", r.Version)
			return false, nil
		}
		if err := row.Recheck(inboxReasons(r.Reasons), inboxRef(r.WaitingFor), now); err != nil {
			return false, fmt.Errorf("%w: retried row: %w", ErrMalformedChunk, err)
		}
		return true, nil
	})
	if errors.Is(err, ErrMalformedChunk) {
		return err
	}
	if err != nil {
		return fmt.Errorf("apply chunk: recheck retried rows: %w", err)
	}
	return nil
}

// cascade releases, for a retry, the open rows waiting for the keys it claimed, of the cascade kinds,
// as one imports.held_rows_released.v1 per kind, import and [bulkimport.MaxRows] rows (design D3:
// waiting rows cascade only on retry, never on a commit).
func (h ApplyChunkHandler) cascade(ctx context.Context, cmd ApplyChunk, now time.Time) error {
	f := cmd.Facts
	if !f.Retry || len(f.CascadeKinds) == 0 || len(f.Claims) == 0 {
		return nil
	}
	tid, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return fmt.Errorf("%w: tenant id: %w", ErrMalformedChunk, err)
	}
	keys := make([]string, len(f.Claims))
	for i, c := range f.Claims {
		keys[i] = c.SourceKey
	}
	waiting, err := h.rows.ListOpenWaitingOn(ctx, cmd.TenantID, string(cmd.Kind), keys)
	if err != nil {
		return fmt.Errorf("apply chunk: list waiting rows: %w", err)
	}
	type group struct{ kind, importID string }
	groups := map[group][]integrationevents.ReleasedRow{}
	for _, r := range waiting {
		if !slices.Contains(f.CascadeKinds, bulkimport.Kind(r.Kind())) {
			continue
		}
		rowID, err := uuid.Parse(r.ID().String())
		if err != nil {
			return fmt.Errorf("%w: waiting row id: %w", ErrMalformedChunk, err)
		}
		g := group{r.Kind(), r.ImportID()}
		groups[g] = append(groups[g], integrationevents.ReleasedRow{RowID: rowID, Version: int64(r.Version()),
			SourceKey: r.SourceKey(), Payload: r.Payload()})
	}
	order := slices.SortedFunc(maps.Keys(groups), func(a, b group) int {
		return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.importID, b.importID))
	})
	cascade := make([]string, len(f.CascadeKinds))
	for i, k := range f.CascadeKinds {
		cascade[i] = string(k)
	}
	var events []integrationevents.Event
	for _, g := range order {
		imp, err := uuid.Parse(g.importID)
		if err != nil {
			return fmt.Errorf("%w: import id of a waiting row: %w", ErrMalformedChunk, err)
		}
		n := 0
		for rows := range slices.Chunk(groups[g], bulkimport.MaxRows) {
			events = append(events, integrationevents.HeldRowsReleasedV1{
				ReleaseID:     releaseID(f.ChunkID, g.kind, g.importID, n),
				TenantIDClaim: tid, ImportID: imp, Kind: g.kind,
				Actor:        bulkimport.Actor{MembershipID: f.ActorMembershipID, OperatorPersonID: f.OperatorPersonID},
				CascadeKinds: cascade, Rows: rows, OccurredAtUTC: now.UTC(),
			})
			n++
		}
	}
	if err := h.outbox.EnqueueInTx(ctx, events...); err != nil {
		return fmt.Errorf("apply chunk: enqueue releases: %w", err)
	}
	return nil
}

// releaseID names a release from the chunk that causes it, so a chunk applied again (a redelivery of
// the whole event) releases under the same ids.
func releaseID(chunkID uuid.UUID, kind, importID string, n int) uuid.UUID {
	return uuid.NewSHA1(chunkID, fmt.Appendf(nil, "%s|%s|%d", kind, importID, n))
}

// heldRowID names a held row from the chunk that holds it and what it holds, so a chunk applied again
// inserts the same row again (the insert is ON CONFLICT DO NOTHING): the apply is idempotent on its
// own, whatever the chunk ledger says (ADR 0067).
func heldRowID(chunkID uuid.UUID, kind bulkimport.Kind, key string, fingerprint []byte) inbox.ID {
	return inbox.ID(uuid.NewSHA1(chunkID, fmt.Appendf(nil, "held|%s|%s|%x", kind, key, fingerprint)).String())
}
