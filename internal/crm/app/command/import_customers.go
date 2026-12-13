package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ImportCustomersCommand is one chunk of a customers import into TenantID by Actor (exactly one of a member
// and an operator person, preflight H1). CommandID is the request's X-Command-Id: a commit requires one.
// Retry marks a retry of rows the Import inbox holds (design 2026-12-12 §4.2.3): the rows are read through
// the [HeldRowReader] and land under the import that held them, so Request carries none; ChunkID names the
// chunk (zero: a fresh one; the released-rows subscriber derives one, so a redelivery is the same chunk to
// the import log).
type ImportCustomersCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportCustomerRow]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	// Released is the released-rows subscriber's: see [bulkimport.ChunkIn]; the rows it skipped are on the result.
	Released bool
	ChunkID  uuid.UUID
}

// ImportCustomersHandler lands a chunk of the Customers sheet row by row as CRM leads (ADR 0081; D5): every
// row ends created, incomplete (a gap field missing: [crmlead.CrmLead.MissingFields]), already there, or to
// fix. bulkimport.Triage applies rules 1 to 3, a key already there being one a lead carries (the record is
// its own claim, design §4.2.1); a phone another lead holds, or an earlier row of the chunk carries, is rule
// 4 (clashes_with: one phone is one customer); the row rules (6 and 7) drop what a lead cannot keep, with a
// note. A commit is one tenant transaction: the leads in one statement (their Registered event drains with
// them), then ONE CustomersImportedV1 that carries the chunk's claims and its to-fix rows for the Import
// inbox. A retry reads its held rows, lands them the same way under their import, and its event names them.
type ImportCustomersHandler struct {
	uow        pg.TenantUnitOfWork
	leads      crmlead.Repository
	phones     crmlead.PhoneFinder
	held       HeldRowReader
	events     ImportEventEnqueuer
	now        func() time.Time
	newID      func() crmlead.ID
	newChunkID func() uuid.UUID
	// owners, history and newHistoryID are the owner step's (lane OW, [ImportCustomersHandler.WithOwners]).
	owners       OwnerDirectory
	history      assignmenthistory.Repository
	newHistoryID func() assignmenthistory.ID
}

// NewImportCustomersHandler wires the handler; every dependency is required, and a nil now panics (M2).
func NewImportCustomersHandler(uow pg.TenantUnitOfWork, leads crmlead.Repository, phones crmlead.PhoneFinder, held HeldRowReader,
	events ImportEventEnqueuer, now func() time.Time, newID func() crmlead.ID, newChunkID func() uuid.UUID,
) ImportCustomersHandler {
	if uow == nil || leads == nil || phones == nil || held == nil || events == nil || now == nil || newID == nil || newChunkID == nil {
		panic("command: NewImportCustomersHandler all dependencies required")
	}
	return ImportCustomersHandler{uow: uow, leads: leads, phones: phones, held: held, events: events, now: now,
		newID: newID, newChunkID: newChunkID}
}

// Handle lands the chunk and answers every row's outcome, in row order ([bulkimport.RunChunk]).
// A commit without a command id is bulkimport.ErrCommandIDRequired, refused before anything is read. A key or
// phone another import took under the commit is bulkimport.ErrConflict, and nothing of the chunk is written.
func (h ImportCustomersHandler) Handle(ctx context.Context, cmd ImportCustomersCommand) (bulkimport.LandingResult, error) {
	return bulkimport.RunChunk(ctx, bulkimport.ChunkSteps[ImportCustomerRow]{Kind: bulkimport.KindCustomers,
		InTenantTx: h.uow.WithinTenantTx, Read: h.readHeld, Conflict: keyTaken,
		Dry: func(ctx context.Context, req bulkimport.LandingRequest[ImportCustomerRow]) ([]bulkimport.Landed, error) {
			out, _, _, err := h.decide(ctx, cmd.TenantID, cmd.Actor, req, decideDry, h.now())
			return out, err
		},
		Land: func(ctx context.Context, req bulkimport.LandingRequest[ImportCustomerRow], retry *bulkimport.RetryOf) ([]bulkimport.Landed, error) {
			return h.land(ctx, cmd, req, retry, h.now())
		}},
		bulkimport.ChunkIn[ImportCustomerRow]{TenantID: cmd.TenantID.String(), Actor: cmd.Actor, Request: cmd.Request, CommandID: cmd.CommandID, Retry: cmd.Retry,
			Released: cmd.Released})
}

// land writes what decide judged, in the transaction on ctx: the new leads (their Registered event drains
// with them) and the chunk's event, which carries the claims, the to-fix rows to hold and, on a retry, how
// each retried row landed.
func (h ImportCustomersHandler) land(ctx context.Context, cmd ImportCustomersCommand, req bulkimport.LandingRequest[ImportCustomerRow], retry *bulkimport.RetryOf, now time.Time) ([]bulkimport.Landed, error) {
	out, made, holds, err := h.decide(ctx, cmd.TenantID, cmd.Actor, req, landMode(retry != nil), now)
	if err != nil {
		return nil, err
	}
	if err := h.leads.AddMany(ctx, cmd.TenantID, made); err != nil {
		return nil, err
	}
	if err := h.recordOwners(ctx, cmd.TenantID, made, req.ImportID, now); err != nil {
		return nil, err
	}
	chunk := bulkimport.Chunk{Tenant: tenancy.ID(cmd.TenantID.String()), Actor: cmd.Actor, ImportID: req.ImportID,
		Kind: bulkimport.KindCustomers, FileName: req.FileName, LastChunk: req.LastChunk, Retry: retry != nil}
	var retried []bulkimport.RetriedRow
	if retry != nil {
		chunk.CascadeKinds = retry.CascadeKinds
		retried = bulkimport.RetriedRows(retry.Rows, out)
	}
	chunkID := cmd.ChunkID
	if chunkID == uuid.Nil {
		chunkID = h.newChunkID()
	}
	tid, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return nil, fmt.Errorf("import customers: tenant id: %w", err)
	}
	leadIDs := make([]uuid.UUID, 0, len(made))
	for _, l := range made {
		id, err := uuid.Parse(l.ID().String())
		if err != nil {
			return nil, fmt.Errorf("import customers: lead id %q: %w", l.ID(), err)
		}
		leadIDs = append(leadIDs, id)
	}
	ev := integrationevents.CustomersImportedV1{ChunkFacts: bulkimport.ChunkFactsOf(chunk, out, holds, retried, chunkID, now), TenantIDClaim: tid, LeadIDs: leadIDs}
	if err := h.events.EnqueueInTx(ctx, ev); err != nil {
		return nil, fmt.Errorf("import customers: enqueue: %w", err)
	}
	return out, nil
}

// decideMode is what decide judges for: a first landing, a retry of held rows (their to-fix rows are held
// already) or a dry run (which writes nothing, so it names no record it would make).
type decideMode int

const (
	decideCommit decideMode = iota
	decideRetry
	decideDry
)

// landMode is the mode of a write: a retry when the chunk retries held rows.
func landMode(retry bool) decideMode {
	if retry {
		return decideRetry
	}
	return decideCommit
}

// decide judges every row of the chunk and builds the leads of the rows that land, in row order, and the
// to-fix rows as the inbox would hold them (none on a retry: they are held already). It reads only.
func (h ImportCustomersHandler) decide(ctx context.Context, tenantID tenant.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[ImportCustomerRow], mode decideMode, now time.Time) ([]bulkimport.Landed, []*crmlead.CrmLead, []bulkimport.Held, error) {
	retry := mode == decideRetry
	rows := req.Rows
	keys := make([]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, r.Key)
	}
	// The record says the key is there, and which import landed it: Triage tells a repeat inside this import
	// (duplicate_in_workbook, ADR 0081 rule 2) from a key an earlier import landed (already_there). On a
	// retry TriageImport is the nil id, so a key the retried row's own import landed since is already there.
	known, err := h.known(ctx, tenantID, keys)
	if err != nil {
		return nil, nil, nil, err
	}
	out := bulkimport.Triage(bulkimport.KindCustomers, bulkimport.TriageImport(req.ImportID, retry), rows, known, req.AssumeKeys[bulkimport.KindCustomers])
	customers := make(map[int]customerRow, len(rows))
	for i := range rows {
		if out[i].State != "" {
			continue
		}
		c := normaliseCustomer(rows[i])
		out[i].Notes = c.notes
		if len(c.reasons) > 0 {
			out[i].State, out[i].Reasons = bulkimport.StateToFix, c.reasons
			continue
		}
		customers[i] = c
	}
	taken, err := bulkimport.NewTaken(mode == decideDry, req.AssumeTaken).Confirm(ctx, req.ImportID,
		func(ctx context.Context, keys []string) (map[string]bulkimport.Known, error) {
			return h.known(ctx, tenantID, keys)
		})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import customers: %w", err)
	}
	if err := h.blankSharedPhones(ctx, tenantID, rows, out, customers, taken); err != nil {
		return nil, nil, nil, err
	}
	var made []*crmlead.CrmLead
	for i := range rows {
		c, ok := customers[i]
		if !ok {
			continue
		}
		origin, err := bulkimport.NewOrigin(req.ImportID, rows[i].Key)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("import customers: row %d: %w", i, err)
		}
		l, err := crmlead.NewImported(h.newID(), tenantID, c.profile, origin, bulkimport.AuthorOf(actor), actor.OperatorPersonID, now)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("import customers: row %d: %w", i, err)
		}
		made = append(made, l)
		out[i].ID, out[i].MissingFields = l.ID().String(), l.MissingFields()
		out[i].State = bulkimport.StateCreated
		if p := c.profile.PhoneE164; p != "" {
			out[i].Takes = []string{bulkimport.TakenValue(fieldPhone, p)}
		}
		if len(out[i].MissingFields) > 0 {
			out[i].State = bulkimport.StateIncomplete
		}
	}
	if err := h.settleOwners(ctx, tenantID, req, out, made, now); err != nil {
		return nil, nil, nil, err
	}
	if retry {
		return out, made, nil, nil
	}
	holds, err := bulkimport.HoldToFix(rows, out, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	return out, made, holds, nil
}

// known is the leads that carry keys, and the import that landed each: rule 3's lookup, and a commit's
// check of the rows assume_taken names ([bulkimport.Taken.Confirm]).
func (h ImportCustomersHandler) known(ctx context.Context, tid tenant.ID, keys []string) (map[string]bulkimport.Known, error) {
	there, err := h.leads.ListIDsBySourceKeys(ctx, tid, bulkimport.StorableKeys(keys))
	if err != nil {
		return nil, fmt.Errorf("import customers: known keys: %w", err)
	}
	known := make(map[string]bulkimport.Known, len(there))
	for k, r := range there {
		known[k] = bulkimport.Known{RecordID: r.ID.String(), ImportID: r.ImportID}
	}
	return known, nil
}

// blankSharedPhones is rule 4 for a customer's phone, which an import never holds a row for (owner,
// 2026-12-14): one phone is one customer, so the first to claim it keeps it, a lead that holds it or the
// first row of the workbook that carries it, and a later row lands without it (a gap) with a
// phone_shared_blanked note naming who kept it: the workbook row where there is one (an earlier chunk's row
// from taken, else an earlier row of the chunk), else the lead. A dry run and a commit name the same.
func (h ImportCustomersHandler) blankSharedPhones(ctx context.Context, tid tenant.ID, rows []ImportCustomerRow, out []bulkimport.Landed,
	customers map[int]customerRow, taken bulkimport.Taken,
) error {
	var phones []string
	for i := range rows {
		if c, ok := customers[i]; ok && c.profile.PhoneE164 != "" {
			phones = append(phones, c.profile.PhoneE164)
		}
	}
	if len(phones) == 0 {
		return nil
	}
	holders, err := h.phones.ListByPhones(ctx, tid, phones)
	if err != nil {
		return fmt.Errorf("import customers: phones taken: %w", err)
	}
	first := map[string]int{}
	for i := range rows {
		c, ok := customers[i]
		if !ok || c.profile.PhoneE164 == "" {
			continue
		}
		note := completeness.Note{Field: fieldPhone, Code: notePhoneSharedBlanked, Original: rows[i].Phone}
		holder, held := holders[c.profile.PhoneE164]
		if earlier := taken.First(bulkimport.KindCustomers, bulkimport.TakenValue(fieldPhone, c.profile.PhoneE164), holder.String()); earlier != nil {
			note.Ref = &completeness.NoteRef{Kind: string(earlier.Kind), SourceKey: earlier.SourceKey}
		} else if j, ok := first[c.profile.PhoneE164]; ok {
			note.Ref = &completeness.NoteRef{Kind: string(bulkimport.KindCustomers), SourceKey: rows[j].Key}
		} else if held {
			note.RecordID = holder.String()
		} else {
			first[c.profile.PhoneE164] = i
			continue
		}
		c.profile.PhoneE164 = ""
		c.notes = append(c.notes, note)
		customers[i] = c
		out[i].Notes = c.notes
	}
	return nil
}
