package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// SupplierFact is what the catalogue import reads of a Purchase supplier: its id, its name and
// its manufacturing licence ("" when it has none).
type SupplierFact struct {
	ID, Name, MfgLicence string
}

// SupplierFactsAsk names the suppliers a chunk's rows point at: by the import source key a supplier
// landed under (a row's manufacturer_key) and by exact name.
type SupplierFactsAsk struct {
	Keys  []string
	Names []string
}

// SupplierFactSet is the suppliers [SupplierFactsReader] found: ByKey keyed by source key, ByName keyed
// by the name exactly as it was asked. A name matches one supplier, case and the outer spaces
// ignored; a name that two suppliers share matches none.
type SupplierFactSet struct {
	ByKey  map[string]SupplierFact
	ByName map[string]SupplierFact
}

// SupplierFactsReader reads the facts of a company's suppliers by source key and by exact name (the
// Purchase module, through the composition-root bridge, a read only: a supplier is not Inventory's to
// write or to lock).
type SupplierFactsReader interface {
	Facts(ctx context.Context, tenantID tenant.ID, ask SupplierFactsAsk) (SupplierFactSet, error)
}

// importDeps is what both catalogue import handlers run a chunk with. held answers the held rows a retry
// lands again.
type importDeps struct {
	uow        pg.UnitOfWork
	suppliers  SupplierFactsReader
	held       HeldRowReader
	events     OutboxEnqueuer
	now        func() time.Time
	newChunkID func() uuid.UUID
}

func (d importDeps) check(name string) {
	if d.uow == nil || d.suppliers == nil || d.held == nil || d.events == nil || d.newChunkID == nil {
		panic("command: " + name + " all dependencies required")
	}
}

// chunkMeta is one chunk's request facts, whatever its kind.
type chunkMeta struct {
	tenantID  tenant.ID
	actor     bulkimport.Actor
	importID  uuid.UUID
	fileName  string
	dryRun    bool
	lastChunk bool
	retry     bool
	commandID uuid.UUID
	// chunkID is the chunk's id when the caller fixes it (the cascade's deterministic id); zero for a
	// fresh one.
	chunkID uuid.UUID
	// retried are a retry's rows, in chunk order, and cascade the kinds its cascade may release.
	retried []bulkimport.RowRef
	cascade []bulkimport.Kind
	// taken is what the earlier chunks of the import took (the request's assume_taken; none on a retry).
	taken bulkimport.Taken
}

// author is the membership and operator person the chunk's records carry ([importDeps.begin]
// checked exactly one is set).
func (c chunkMeta) author() (membership.ID, uuid.UUID) {
	if c.actor.MembershipID == uuid.Nil {
		return "", c.actor.OperatorPersonID
	}
	return membership.ID(c.actor.MembershipID.String()), c.actor.OperatorPersonID
}

// metaOf is the facts of one chunk of req. A retry is never a dry run; a retry's rows must be the
// request's rows (checked by the handler).
func metaOf[R any](tid tenant.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[R], commandID uuid.UUID, retry *bulkimport.RetryOf, chunkID uuid.UUID) chunkMeta {
	c := chunkMeta{tenantID: tid, actor: actor, importID: req.ImportID, fileName: req.FileName,
		dryRun: req.DryRun && retry == nil, lastChunk: req.LastChunk, retry: retry != nil, commandID: commandID, chunkID: chunkID,
		taken: bulkimport.NewTaken(req.DryRun && retry == nil, req.AssumeTaken)}
	if retry != nil {
		c.retried, c.cascade = retry.Rows, retry.CascadeKinds
	}
	return c
}

// sourceReference is what a record the chunk posts says it came from: its import.
func (c chunkMeta) sourceReference() string { return "import:" + c.importID.String() }

// draft is a judged row of any catalogue kind: the earlier row of the chunk whose value it repeats
// (-1 for none) and whether it built its record.
type draft interface {
	clashIndex() int
	built() bool
}

// runChunk is the one shape of a catalogue kind's chunk: begin, then in the chunk's transaction
// judge every row and, on a commit, name the records the repeated rows clash with; hold the to-fix rows
// (bulkimport.HoldToFix: a dry run's rows too, so it notes what a held copy loses as its commit will)
// and, on a commit, write; a unique clash met on the write (clashes) is [bulkimport.ErrConflict]. A dry
// run answers no ids but the records already there. name prefixes every error.
func runChunk[D draft, R any](ctx context.Context, d importDeps, name string, c chunkMeta, rows []R, // arch-test:bare-any-generic — R is the kind's row DTO; it is only marshalled.
	judge func(ctx context.Context) ([]bulkimport.Landed, []D, error),
	write func(ctx context.Context, res []bulkimport.Landed, drafts []D, holds []bulkimport.Held) error,
	clashes ...error,
) (bulkimport.LandingResult, error) {
	if err := d.begin(c); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("%s: %w", name, err)
	}
	var res []bulkimport.Landed
	err := d.within(ctx, func(ctx context.Context) error {
		var (
			drafts []D
			err    error
		)
		if res, drafts, err = judge(ctx); err != nil {
			return err
		}
		if !c.dryRun {
			for i, dr := range drafts {
				if j := dr.clashIndex(); j >= 0 && drafts[j].built() {
					res[i].Reasons[0].RecordID = res[j].ID
				}
			}
		}
		holds, err := bulkimport.HoldToFix(rows, res, nil)
		if err != nil || c.dryRun {
			return err
		}
		return write(ctx, res, drafts, holds)
	})
	if err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("%s: %w", name, mapConflict(err, clashes...))
	}
	if c.dryRun {
		bulkimport.ForDryRun(res)
	}
	return bulkimport.LandingResult{ImportID: c.importID, Rows: res}, nil
}

// begin checks what a chunk needs before anything is read (bulkimport.CheckStart): exactly one author,
// a retry's import, a commit's command id. The port spent the company's budget; a retry spends none.
func (d importDeps) begin(c chunkMeta) error {
	return bulkimport.CheckStart(bulkimport.Start{Actor: c.actor, ImportID: c.importID,
		DryRun: c.dryRun, Retry: c.retry, CommandID: c.commandID})
}

// within runs fn in the chunk's own tenant transaction (a retry's too: it lands the held row in this
// module's transaction, never the Import inbox's).
func (d importDeps) within(ctx context.Context, fn func(ctx context.Context) error) error {
	return d.uow.WithinTx(ctx, pg.TxScopeTenant, fn)
}

// makerRef is how a row names its manufacturer: a supplier source key, a name, or both.
type makerRef struct{ key, name string }

// makers resolves the manufacturers rows name: by supplier source key (a landed supplier) first,
// then, on a dry run, by a key in assumed, else by exact name. Only rows still to decide are asked.
func (d importDeps) makers(ctx context.Context, tenantID tenant.ID, refs []makerRef, assumed []string) (func(makerRef) (SupplierFact, batch.MakerLink), error) {
	var keys, names []string
	for _, r := range refs {
		if r.key != "" {
			keys = append(keys, r.key)
		}
		if r.name != "" {
			names = append(names, r.name)
		}
	}
	set := SupplierFactSet{}
	if len(keys) > 0 || len(names) > 0 {
		var err error
		if set, err = d.suppliers.Facts(ctx, tenantID, SupplierFactsAsk{Keys: keys, Names: names}); err != nil {
			return nil, fmt.Errorf("read the suppliers: %w", err)
		}
	}
	assumedKeys := make(map[string]bool, len(assumed))
	for _, k := range assumed {
		assumedKeys[k] = true
	}
	return func(r makerRef) (SupplierFact, batch.MakerLink) {
		if f, ok := set.ByKey[r.key]; ok && r.key != "" {
			return f, batch.MakerLanded
		} else if r.key != "" && assumedKeys[r.key] {
			return SupplierFact{}, batch.MakerAssumed
		}
		if r.name == "" {
			return SupplierFact{}, batch.MakerUnknown
		}
		if f, ok := set.ByName[r.name]; ok {
			return f, batch.MakerLanded
		}
		return SupplierFact{}, batch.MakerUnknown
	}, nil
}

// land writes a commit's one chunk event: the chunk's facts ([bulkimport.ChunkFactsOf]: the tally, a
// claim per created or incomplete row, the to-fix rows to hold, a retry's rows and how each landed)
// and the records the chunk created, through the outbox in the chunk's transaction. The Import inbox is
// fed from this event alone. newEvent builds the kind's event from the facts and the created ids.
func land(ctx context.Context, d importDeps, kind bulkimport.Kind, c chunkMeta, res []bulkimport.Landed, holds []bulkimport.Held,
	newEvent func(f bulkimport.ChunkFacts, tenantID uuid.UUID, recordIDs []uuid.UUID) integrationevents.Event,
) error {
	tenantUUID, err := uuid.Parse(c.tenantID.String())
	if err != nil {
		return fmt.Errorf("tenant id: %w", err)
	}
	chunkID := c.chunkID
	if chunkID == uuid.Nil {
		chunkID = d.newChunkID()
	}
	facts := bulkimport.ChunkFactsOf(bulkimport.Chunk{Tenant: tenancy.ID(c.tenantID.String()), Actor: c.actor,
		ImportID: c.importID, Kind: kind, FileName: c.fileName, Retry: c.retry, CascadeKinds: c.cascade, LastChunk: c.lastChunk},
		res, holds, retriedRows(c.retried, res), chunkID, d.now())
	ids, err := recordIDs(res)
	if err != nil {
		return err
	}
	if err := d.events.EnqueueInTx(ctx, newEvent(facts, tenantUUID, ids)); err != nil {
		return fmt.Errorf("enqueue the chunk event: %w", err)
	}
	return nil
}

// checkRetryRows refuses a retry whose rows are not the request's rows (one RowRef per row, in order).
func checkRetryRows(retry *bulkimport.RetryOf, rows int) error {
	if retry != nil && len(retry.Rows) != rows {
		return fmt.Errorf("a retry names %d rows for %d request rows", len(retry.Rows), rows)
	}
	return nil
}

// retriedRows is how each retried row landed, at the version the retry read (res is in the rows' order).
func retriedRows(rows []bulkimport.RowRef, res []bulkimport.Landed) []bulkimport.RetriedRow {
	if len(rows) == 0 {
		return nil
	}
	out := make([]bulkimport.RetriedRow, len(rows))
	for i, ref := range rows {
		out[i] = bulkimport.RetriedRow{RowID: ref.RowID, Version: ref.Version, State: res[i].State,
			Reasons: res[i].Reasons, WaitingFor: bulkimport.WaitingFor(res[i].Reasons)}
	}
	return out
}

// recordIDs is the ids of the created rows of res, in row order, as UUIDs.
func recordIDs(res []bulkimport.Landed) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, r := range res {
		if r.State == bulkimport.StateCreated || r.State == bulkimport.StateIncomplete {
			id, err := uuid.Parse(r.ID)
			if err != nil {
				return nil, fmt.Errorf("record id of row %d: %w", r.Index, err)
			}
			out = append(out, id)
		}
	}
	return out, nil
}

// toFix marks row i to fix for reason.
func toFix(res []bulkimport.Landed, i int, reasons ...bulkimport.Reason) {
	res[i].State, res[i].Reasons, res[i].ID, res[i].Notes, res[i].MissingFields = bulkimport.StateToFix, reasons, "", nil, nil
}

// landedState is the state of a record created with gaps.
func landedState(gaps []completeness.Gap) bulkimport.State {
	if len(gaps) > 0 {
		return bulkimport.StateIncomplete
	}
	return bulkimport.StateCreated
}

// note is a dropped value's note (completeness.DroppedNote: one holding U+0000 is never quoted).
func note(field, code, original string) completeness.Note {
	return completeness.DroppedNote(field, code, original)
}

// trimmed is s without its outer spaces.
func trimmed(s string) string { return strings.TrimSpace(s) }

// mapConflict turns a unique clash the commit met (a record or key another writer took after the
// chunk was judged) into [bulkimport.ErrConflict]: the chunk rolls back whole and the importer
// checks the file again.
func mapConflict(err error, clashes ...error) error {
	for _, c := range clashes {
		if errors.Is(err, c) {
			return fmt.Errorf("%w: %w", bulkimport.ErrConflict, err)
		}
	}
	return err
}
