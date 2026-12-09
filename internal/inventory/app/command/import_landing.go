package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// SupplierFact is what the catalogue import reads of a Purchase supplier: its id, its name and
// its manufacturing licence ("" when it has none).
type SupplierFact struct {
	ID, Name, MfgLicence string
}

// SupplierFactSet is the suppliers [SupplierFactsReader] found: ByID keyed by supplier id, ByName keyed
// by the name exactly as it was asked. A name matches one supplier, case and the outer spaces
// ignored; a name that two suppliers share matches none.
type SupplierFactSet struct {
	ByID   map[string]SupplierFact
	ByName map[string]SupplierFact
}

// SupplierFactsReader reads the facts of a company's suppliers by id and by exact name (the Purchase
// module, through the composition-root bridge, in the chunk's transaction).
type SupplierFactsReader interface {
	Facts(ctx context.Context, tenantID tenant.ID, ids []string, exactNames []string) (SupplierFactSet, error)
}

// The note codes of the catalogue import (the shared ones are completeness'): why a value was
// dropped or changed.
const (
	// NoteGSTRateNotActive: the row's GST % is not an active rate of the company's list.
	NoteGSTRateNotActive = "gst_rate_not_active"
	// NoteInFuture: the manufacture date is after the company's business day.
	NoteInFuture = "in_future"
	// NoteNegativeStockZeroed: a negative opening stock was taken as none.
	NoteNegativeStockZeroed = "negative_stock_zeroed"
	// NoteExpiredNoStock: the batch is past its printed expiry, so its opening stock was not taken in.
	NoteExpiredNoStock = "expired_no_stock"
)

// importDeps is what both catalogue import handlers run a chunk with.
type importDeps struct {
	uow        pg.UnitOfWork
	ledger     bulkimport.Ledger
	suppliers  SupplierFactsReader
	events     OutboxEnqueuer
	budget     bulkimport.Limiter
	now        func() time.Time
	newChunkID func() uuid.UUID
}

func (d importDeps) check(name string) {
	if d.uow == nil || d.ledger == nil || d.suppliers == nil || d.events == nil || d.budget == nil || d.newChunkID == nil {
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
}

// author is the membership and operator person the chunk's records carry ([importDeps.begin]
// checked exactly one is set).
func (c chunkMeta) author() (membership.ID, uuid.UUID) {
	if c.actor.MembershipID == uuid.Nil {
		return "", c.actor.OperatorPersonID
	}
	return membership.ID(c.actor.MembershipID.String()), c.actor.OperatorPersonID
}

// begin checks what a chunk needs before anything is read: exactly one author, a commit's command
// id, and the company's budget (a retry from the inbox runs inside another command and spends none).
func (d importDeps) begin(c chunkMeta) error {
	m, op := c.author()
	if err := completeness.CheckAuthor(m.String(), op); err != nil {
		return err
	}
	if c.retry {
		return nil
	}
	if !c.dryRun && c.commandID == uuid.Nil {
		return bulkimport.ErrCommandIDRequired
	}
	return bulkimport.Spend(d.budget, tenancy.ID(c.tenantID.String()))
}

// within runs fn in the chunk's transaction: a new one, or for a retry the caller's (the inbox
// retry and the chunk commit together); a retry without one is [pg.ErrNoActiveTx].
func (d importDeps) within(ctx context.Context, c chunkMeta, fn func(ctx context.Context) error) error {
	if c.retry {
		if err := pg.RequireTx(ctx); err != nil {
			return err
		}
		return fn(ctx)
	}
	return d.uow.WithinTx(ctx, pg.TxScopeTenant, fn)
}

// known is what earlier imports landed under keys of kind.
func (d importDeps) known(ctx context.Context, tenantID tenant.ID, kind bulkimport.Kind, keys []string) (map[string]bulkimport.Known, error) {
	if len(keys) == 0 {
		return map[string]bulkimport.Known{}, nil
	}
	k, err := d.ledger.Known(ctx, tenancy.ID(tenantID.String()), kind, keys)
	if err != nil {
		return nil, fmt.Errorf("read the landed %s keys: %w", kind, err)
	}
	return k, nil
}

// makers resolves the manufacturers rows name: by supplier source key (a landed supplier) first,
// else by exact name. Only rows still to decide are asked.
type makerRef struct{ key, name string }

func (d importDeps) makers(ctx context.Context, tenantID tenant.ID, refs []makerRef) (func(makerRef) (SupplierFact, bool), error) {
	var keys, names []string
	for _, r := range refs {
		if r.key != "" {
			keys = append(keys, r.key)
		}
		if r.name != "" {
			names = append(names, r.name)
		}
	}
	known, err := d.known(ctx, tenantID, bulkimport.KindSuppliers, keys)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(known))
	for _, k := range known {
		ids = append(ids, k.RecordID)
	}
	set := SupplierFactSet{}
	if len(ids) > 0 || len(names) > 0 {
		if set, err = d.suppliers.Facts(ctx, tenantID, ids, names); err != nil {
			return nil, fmt.Errorf("read the suppliers: %w", err)
		}
	}
	return func(r makerRef) (SupplierFact, bool) {
		if k, ok := known[r.key]; ok && r.key != "" {
			if f, ok := set.ByID[k.RecordID]; ok {
				return f, true
			}
		}
		if r.name == "" {
			return SupplierFact{}, false
		}
		f, ok := set.ByName[r.name]
		return f, ok
	}, nil
}

// landedRecord is one row a commit created: its index in the chunk and the record id.
type landedRecord struct {
	index int
	id    string
}

// land runs a commit's ledger steps and its one chunk event: the created rows claim their keys,
// the to-fix rows are held in the Import inbox (never on a retry: the row is in the inbox already),
// and newEvent builds the chunk's event from its facts and the ids of the records it created.
func land[R bulkimport.Keyed](ctx context.Context, d importDeps, kind bulkimport.Kind, c chunkMeta, rows []R, res []bulkimport.Landed,
	newEvent func(f bulkimport.ChunkFacts, tenantID uuid.UUID, recordIDs []uuid.UUID) integrationevents.Event,
) error {
	l := bulkimport.Landing{Claims: map[string]string{}}
	for i, r := range res {
		switch r.State {
		case bulkimport.StateCreated, bulkimport.StateIncomplete:
			l.Claims[r.SourceKey] = r.ID
		case bulkimport.StateToFix:
			if c.retry {
				continue
			}
			payload, err := json.Marshal(rows[i])
			if err != nil {
				return fmt.Errorf("hold row %d: %w", i, err)
			}
			l.Holds = append(l.Holds, bulkimport.Held{SourceKey: r.SourceKey, Payload: payload, Reasons: r.Reasons, WaitingFor: waitingFor(r.Reasons)})
		}
	}
	tid := tenancy.ID(c.tenantID.String())
	held, err := d.ledger.Land(ctx, tid, c.importID, kind, c.actor, l)
	if err != nil {
		return fmt.Errorf("land the chunk: %w", err)
	}
	tenantUUID, err := uuid.Parse(c.tenantID.String())
	if err != nil {
		return fmt.Errorf("tenant id: %w", err)
	}
	created, incomplete, already, _ := bulkimport.Tally(res)
	facts := bulkimport.ChunkFacts{
		ImportID: c.importID, ChunkID: d.newChunkID(), Kind: kind, FileName: c.fileName,
		ActorMembershipID: c.actor.MembershipID, OperatorPersonID: c.actor.OperatorPersonID,
		Created: created + incomplete, Incomplete: incomplete, AlreadyThere: already, Failed: held,
		Retry: c.retry, LastChunk: c.lastChunk, At: d.now().UTC(),
	}
	if c.retry {
		facts.Failed = 0
	}
	ids, err := recordIDs(res)
	if err != nil {
		return err
	}
	if err := d.events.EnqueueInTx(ctx, newEvent(facts, tenantUUID, ids)); err != nil {
		return fmt.Errorf("enqueue the chunk event: %w", err)
	}
	return nil
}

// waitingFor is the parent a to-fix row waits for, nil when it waits for none.
func waitingFor(reasons []bulkimport.Reason) *bulkimport.Ref {
	for _, r := range reasons {
		if r.Code == bulkimport.CodeWaitingFor && r.Ref != nil {
			ref := *r.Ref
			return &ref
		}
	}
	return nil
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

// textReason is the to-fix reason of a required text field over its limit or with characters a
// text column cannot hold; ok is false when the text is fine.
func textReason(field, v string, maxChars int) (bulkimport.Reason, bool) {
	err := textlimit.Chars(field, v, maxChars)
	switch {
	case err == nil:
		return bulkimport.Reason{}, false
	case errors.Is(err, textlimit.ErrInvalidCharacters):
		return bulkimport.Reason{Code: completeness.NoteInvalidCharacters, Field: field}, true
	default:
		return bulkimport.Reason{Code: bulkimport.CodeTooLong, Field: field}, true
	}
}

// landedState is the state of a record created with gaps.
func landedState(gaps []completeness.Gap) bulkimport.State {
	if len(gaps) > 0 {
		return bulkimport.StateIncomplete
	}
	return bulkimport.StateCreated
}

// note is a dropped value's note.
func note(field, code, original string) completeness.Note {
	return completeness.Note{Field: field, Code: code, Original: original}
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
