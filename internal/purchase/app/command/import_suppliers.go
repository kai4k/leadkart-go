package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// ImportSupplierRow is one row of the Suppliers sheet (workbook v1, docs/import/workbook-v1.md), as the
// importer sends it: every cell as text, Go parses and judges each value.
type ImportSupplierRow struct {
	Key              string `json:"source_key"`
	Name             string `json:"name"`
	Kind             string `json:"kind,omitzero"`
	Address1         string `json:"address_1,omitzero"`
	Address2         string `json:"address_2,omitzero"`
	Address3         string `json:"address_3,omitzero"`
	City             string `json:"city,omitzero"`
	Pincode          string `json:"pincode,omitzero"`
	State            string `json:"state,omitzero"`
	GSTIN            string `json:"gstin,omitzero"`
	PAN              string `json:"pan,omitzero"`
	DrugLicence      string `json:"drug_licence,omitzero"`
	MfgLicence       string `json:"mfg_licence,omitzero"`
	Phone            string `json:"phone,omitzero"`
	Email            string `json:"email,omitzero"`
	PaymentTermsDays string `json:"payment_terms_days,omitzero"`
	Status           string `json:"status,omitzero"`
}

// SourceKey is the row's source key, as sent (bulkimport.Keyed).
func (r ImportSupplierRow) SourceKey() string { return r.Key }

// Label is the row's name cell (bulkimport.Keyed).
func (r ImportSupplierRow) Label() string { return r.Name }

// The row members a supplier row's notes and reasons name beside the supplier's own fields.
const (
	importFieldName   = "name"
	importFieldKind   = "kind"
	importFieldStatus = "status"
)

// The Status column's choices (workbook v1); empty is Active.
const (
	importStatusActive   = "active"
	importStatusInactive = "inactive"
)

// ImportSuppliersCommand is one chunk of a supplier import into TenantID by Actor (exactly one of a
// member and an operator person, preflight H1). CommandID is the request's X-Command-Id: a commit
// requires one. Retry marks a retry of rows the Import inbox holds (design 2026-12-12 §4.2.3): the rows
// are read through the [HeldRowReader] and land under the import that held them, so Request carries
// none; ChunkID names the chunk (zero: a fresh one; the released-rows subscriber derives one, so a
// redelivery is the same chunk to the import log).
type ImportSuppliersCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportSupplierRow]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	// Released is the released-rows subscriber's: see [bulkimport.ChunkIn]; the rows it skipped are on the result.
	Released bool
	ChunkID  uuid.UUID
}

// ImportEventEnqueuer writes the chunk events no aggregate carries to the outbox, in the transaction on
// ctx (adapters.OutboxEnqueuer).
type ImportEventEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// ImportSuppliersHandler lands a chunk of the Suppliers sheet row by row (ADR 0081): every row ends
// created, incomplete (its kind's licences missing: [supplier.Supplier.MissingFields], which block only
// receiving goods), already there, or to fix. bulkimport.Triage applies rules 1 to 3, a key already there
// being one a supplier carries (the record is its own claim, design §4.2.1); the one GSTIN rule
// [supplier.GSTINClashes] is rule 4, and this handler rules 6 and 7 (values it cannot keep are dropped
// with a note, by [supplier.NormaliseImport], which every row answers, a to-fix row too; a supplier with
// no state is to fix). An import never goes through a hand-made supplier's licence refusal: a missing
// licence lands the row incomplete.
//
// A dry run reads only. A commit is one tenant transaction: the created and incomplete suppliers in
// one statement (with their Registered event), then ONE SuppliersImportedV1 that carries the chunk's
// claims and its to-fix rows for the Import inbox, which the imports module projects. A retry reads its
// held rows, lands them the same way under their import, and its event names them (Retried).
type ImportSuppliersHandler struct {
	uow        pg.TenantUnitOfWork
	suppliers  supplier.Repository
	held       HeldRowReader
	events     ImportEventEnqueuer
	now        func() time.Time
	newID      func() supplier.ID
	newChunkID func() uuid.UUID
}

// NewImportSuppliersHandler wires the handler; every dependency is required.
func NewImportSuppliersHandler(uow pg.TenantUnitOfWork, suppliers supplier.Repository, held HeldRowReader, events ImportEventEnqueuer, now func() time.Time, newID func() supplier.ID, newChunkID func() uuid.UUID,
) ImportSuppliersHandler {
	if uow == nil || suppliers == nil || held == nil || events == nil || now == nil || newID == nil || newChunkID == nil {
		panic("command: NewImportSuppliersHandler all dependencies required")
	}
	return ImportSuppliersHandler{uow: uow, suppliers: suppliers, held: held, events: events, now: now,
		newID: newID, newChunkID: newChunkID}
}

// Handle lands the chunk and answers every row's outcome, in row order ([bulkimport.RunChunk]). A commit without a
// command id is bulkimport.ErrCommandIDRequired, refused before anything is read; a dry run or a commit
// then is checked again here (the port checked it and spent the company's bulk budget first). A record or
// a key another import took under the commit is bulkimport.ErrConflict, and nothing of the chunk is
// written. A retry reads its held rows and lands them under the import that held them (design §4.2.3).
func (h ImportSuppliersHandler) Handle(ctx context.Context, cmd ImportSuppliersCommand) (bulkimport.LandingResult, error) {
	return bulkimport.RunChunk(ctx, bulkimport.ChunkSteps[ImportSupplierRow]{Kind: bulkimport.KindSuppliers, InTenantTx: h.uow.WithinTenantTx, Read: readHeld(h.held), Conflict: keyTaken,
		Dry: func(ctx context.Context, req bulkimport.LandingRequest[ImportSupplierRow]) ([]bulkimport.Landed, error) {
			out, _, _, err := h.decide(ctx, cmd.TenantID, cmd.Actor, req, false, h.now())
			return out, err
		},
		Land: func(ctx context.Context, req bulkimport.LandingRequest[ImportSupplierRow], retry *bulkimport.RetryOf) ([]bulkimport.Landed, error) {
			return h.land(ctx, cmd, req, retry, h.now())
		}},
		bulkimport.ChunkIn[ImportSupplierRow]{TenantID: cmd.TenantID.String(), Actor: cmd.Actor, Request: cmd.Request, CommandID: cmd.CommandID, Retry: cmd.Retry,
			Released: cmd.Released})
}

// land writes what decide judged, in the transaction on ctx: the new suppliers (their Registered event
// drains with them) and the chunk's event, which carries the claims, the to-fix rows to hold and, on a
// retry, how each retried row landed.
func (h ImportSuppliersHandler) land(ctx context.Context, cmd ImportSuppliersCommand, req bulkimport.LandingRequest[ImportSupplierRow], retry *bulkimport.RetryOf, now time.Time) ([]bulkimport.Landed, error) {
	out, made, holds, err := h.decide(ctx, cmd.TenantID, cmd.Actor, req, retry != nil, now)
	if err != nil {
		return nil, err
	}
	if err := h.suppliers.AddMany(ctx, cmd.TenantID, made); err != nil {
		return nil, err
	}
	chunk := bulkimport.Chunk{Tenant: tenancy.ID(cmd.TenantID.String()), Actor: cmd.Actor, ImportID: req.ImportID,
		Kind: bulkimport.KindSuppliers, FileName: req.FileName, LastChunk: req.LastChunk, Retry: retry != nil}
	var retried []bulkimport.RetriedRow
	if retry != nil {
		chunk.CascadeKinds = retry.CascadeKinds
		retried = bulkimport.RetriedRows(retry.Rows, out)
	}
	chunkID := cmd.ChunkID
	if chunkID == uuid.Nil {
		chunkID = h.newChunkID()
	}
	ev, err := chunkEvent(cmd.TenantID, bulkimport.ChunkFactsOf(chunk, out, holds, retried, chunkID, now), made)
	if err != nil {
		return nil, err
	}
	if err := h.events.EnqueueInTx(ctx, ev); err != nil {
		return nil, fmt.Errorf("import suppliers: enqueue: %w", err)
	}
	return out, nil
}

// chunkEvent is the chunk's one SuppliersImportedV1: its facts and the suppliers it made.
func chunkEvent(tenantID tenant.ID, facts bulkimport.ChunkFacts, made []*supplier.Supplier) (integrationevents.SuppliersImportedV1, error) {
	ids := make([]string, len(made))
	for i, s := range made {
		ids[i] = s.ID().String()
	}
	tid, recordIDs, err := chunkIDs(tenantID, "supplier id", ids)
	if err != nil {
		return integrationevents.SuppliersImportedV1{}, fmt.Errorf("import suppliers: %w", err)
	}
	return integrationevents.SuppliersImportedV1{ChunkFacts: facts, TenantIDClaim: tid, SupplierIDs: recordIDs}, nil
}

// decide judges every row of the chunk (rules 1 to 7) and builds the suppliers of the rows that land,
// in row order, and the to-fix rows as the inbox would hold them (none on a retry: they are held
// already). It reads only.
func (h ImportSuppliersHandler) decide(ctx context.Context, tenantID tenant.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[ImportSupplierRow], retry bool, now time.Time) ([]bulkimport.Landed, []*supplier.Supplier, []bulkimport.Held, error) {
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
	out := bulkimport.Triage(bulkimport.KindSuppliers, bulkimport.TriageImport(req.ImportID, retry), rows, known, req.AssumeKeys[bulkimport.KindSuppliers])
	drafts := make([]supplierDraft, len(rows))
	gstinDrafts := make([]supplier.Draft, len(rows)) // the rows still to decide, for the one GSTIN rule
	var gstins []string
	for i, r := range rows {
		if out[i].State == "" {
			drafts[i] = readSupplierRow(r)
			g := drafts[i].details.GSTIN
			gstinDrafts[i] = supplier.Draft{Key: r.Key, GSTIN: g, Active: !drafts[i].inactive, Refused: len(drafts[i].problems) > 0}
			if g != "" {
				gstins = append(gstins, g)
			}
		}
	}
	live, err := h.suppliers.ListLiveGSTINs(ctx, tenantID, gstins)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import suppliers: live gstins: %w", err)
	}
	clash := supplier.GSTINClashes(gstinDrafts, live)
	taken, err := bulkimport.NewTaken(req.DryRun && !retry, req.AssumeTaken).Confirm(ctx, req.ImportID,
		func(ctx context.Context, keys []string) (map[string]bulkimport.Known, error) {
			return h.known(ctx, tenantID, keys)
		})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import suppliers: %w", err)
	}
	earlierChunks(clash, gstinDrafts, live, taken)
	var made []*supplier.Supplier
	for i := range rows {
		if out[i].State != "" {
			continue
		}
		d := drafts[i]
		var reasons []bulkimport.Reason
		if c, ok := clash[i]; ok {
			reasons = append(reasons, clashReason(c))
		}
		reasons = append(reasons, d.problems...)
		if len(reasons) > 0 {
			out[i].State, out[i].Reasons, out[i].Notes = bulkimport.StateToFix, reasons, d.notes
			continue
		}
		origin, err := bulkimport.NewOrigin(req.ImportID, rows[i].Key)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("import suppliers: row %d: %w", i, err)
		}
		s, err := supplier.NewImported(supplier.NewInput{ID: h.newID(), TenantID: tenantID,
			Actor: membershipOf(actor), Operator: actor.OperatorPersonID, Details: d.details, Now: now, Inactive: d.inactive}, origin)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("import suppliers: row %d: %w", i, err)
		}
		made = append(made, s)
		out[i].ID, out[i].Notes, out[i].MissingFields = s.ID().String(), d.notes, s.MissingFields()
		out[i].State = bulkimport.StateCreated
		if g := d.details.GSTIN; g != "" && !d.inactive {
			out[i].Takes = []string{bulkimport.TakenValue(supplier.FieldGSTIN, g)}
		}
		if len(out[i].MissingFields) > 0 {
			out[i].State = bulkimport.StateIncomplete
		}
	}
	if retry {
		return out, made, nil, nil
	}
	holds, err := bulkimport.HoldToFix(rows, out, fieldOfMember)
	if err != nil {
		return nil, nil, nil, err
	}
	return out, made, holds, nil
}

// clashReason is rule 4 as a to-fix reason: the live supplier of the company that holds the GSTIN (that
// record) and the earlier row that took it (that row: of this chunk, or of an earlier chunk of the import,
// [earlierChunks]). The rule is [supplier.GSTINClashes], the one create and update keep.
func clashReason(c supplier.Clash) bulkimport.Reason {
	r := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: supplier.FieldGSTIN}
	if c.FirstKey != "" {
		r.Ref = &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: c.FirstKey}
	}
	if !c.Live.IsZero() {
		r.RecordID = c.Live.String()
	}
	return r
}

// known is the suppliers that carry keys, and the import that landed each: rule 3's lookup, and a commit's
// check of the rows assume_taken names ([bulkimport.Taken.Confirm]).
func (h ImportSuppliersHandler) known(ctx context.Context, tid tenant.ID, keys []string) (map[string]bulkimport.Known, error) {
	there, err := h.suppliers.ListIDsBySourceKeys(ctx, tid, bulkimport.StorableKeys(keys))
	if err != nil {
		return nil, fmt.Errorf("import suppliers: known keys: %w", err)
	}
	known := make(map[string]bulkimport.Known, len(there))
	for k, r := range there {
		known[k] = bulkimport.Known{RecordID: r.ID.String(), ImportID: r.ImportID}
	}
	return known, nil
}

// earlierChunks adds to clash the active drafts whose GSTIN an earlier chunk of the import took (taken): the
// row that took it is their first, before any row of this chunk. A dry run landed nothing, so the GSTIN
// clashes with that row; a commit names it beside the live supplier that holds the GSTIN, as the record
// decides ([bulkimport.Taken.First]).
func earlierChunks(clash map[int]supplier.Clash, drafts []supplier.Draft, live map[string]supplier.ID, taken bulkimport.Taken) {
	for i, d := range drafts {
		if !d.Active || d.GSTIN == "" {
			continue
		}
		id := live[d.GSTIN]
		if earlier := taken.First(bulkimport.KindSuppliers, bulkimport.TakenValue(supplier.FieldGSTIN, d.GSTIN), id.String()); earlier != nil {
			clash[i] = supplier.Clash{Live: id, FirstKey: earlier.SourceKey}
		}
	}
}

// membershipOf is the importing member as the supplier records its creator; empty for an operator.
func membershipOf(a bulkimport.Actor) membership.ID {
	if a.MembershipID == uuid.Nil {
		return ""
	}
	return membership.ID(a.MembershipID.String())
}

// supplierDraft is a row read into a supplier's details: what it keeps, the notes on what it dropped
// and the problems that keep it from landing.
type supplierDraft struct {
	details  supplier.Details
	inactive bool
	notes    []completeness.Note
	problems []bulkimport.Reason
}

// readSupplierRow reads the row's cells (rules 6 and 7): the address is Address 1 to 3, City and PIN
// joined by ", "; the state is the GSTIN's (a State column it contradicts is noted), else the State
// column (a state name or a GST state code); an unknown Kind is a trading supplier, an unknown Status
// active, payment terms a whole number, each noted; then [supplier.NormaliseImport] drops what the
// supplier cannot keep. Every note quotes the cell as the file had it. A name over its bound, and a
// State cell that names no state (when no GSTIN settles it), are to fix; a row with neither a GSTIN
// nor a State lands incomplete, its state a gap (owner 2026-12-14).
func readSupplierRow(r ImportSupplierRow) supplierDraft {
	var dr supplierDraft
	note := func(field, original string) {
		dr.notes = append(dr.notes, completeness.DroppedNote(field, completeness.NoteInvalid, original))
	}
	d := supplier.Details{Name: strings.TrimSpace(r.Name), Kind: supplier.KindSupplier, GSTIN: r.GSTIN, PAN: r.PAN,
		Address: joinAddress(r.Address1, r.Address2, r.Address3, r.City, r.Pincode), Phone: r.Phone, Email: r.Email,
		DrugLicence: r.DrugLicence, MfgLicence: r.MfgLicence}
	if k := strings.TrimSpace(r.Kind); k != "" {
		if kd := supplier.Kind(strings.ToLower(k)); kd.IsValid() {
			d.Kind = kd
		} else {
			note(importFieldKind, r.Kind)
		}
	}
	if s := strings.TrimSpace(r.State); s != "" {
		if st, ok := gststate.Resolve(s); ok {
			d.StateCode = st.GSTCode
		} else {
			note(supplier.FieldState, r.State)
		}
	}
	switch strings.ToLower(strings.TrimSpace(r.Status)) {
	case "", importStatusActive:
	case importStatusInactive:
		dr.inactive = true
	default:
		note(importFieldStatus, r.Status)
	}
	if t := strings.TrimSpace(r.PaymentTermsDays); t != "" {
		if n, ok := bulkimport.ParseWhole(t); ok {
			d.PaymentTermsDays = int(n) // outside 0 to 365 days, NormaliseImport drops it
		} else {
			note(supplier.FieldPaymentTermsDays, r.PaymentTermsDays)
		}
	}
	var dropped []completeness.Note
	d, dropped = supplier.NormaliseImport(d, supplier.ImportCells{State: r.State, PaymentTermsDays: r.PaymentTermsDays})
	dr.notes = append(dr.notes, dropped...)
	if err := textlimit.Chars(importFieldName, d.Name, supplier.MaxNameChars); err != nil {
		code := bulkimport.CodeTooLong
		if errors.Is(err, textlimit.ErrInvalidCharacters) {
			code = bulkimport.CodeInvalidCharacters
		}
		dr.problems = append(dr.problems, bulkimport.Reason{Code: code, Field: importFieldName})
	}
	if d.StateCode == "" && strings.TrimSpace(r.State) != "" {
		// The State cell named no state and no GSTIN settled one: a wrong value, held (the reason names
		// the cell, so no note repeats it). An empty cell is a gap the supplier lands with.
		dr.problems = append(dr.problems, bulkimport.Reason{Code: bulkimport.CodeInvalid, Field: supplier.FieldState})
		dr.notes = slices.DeleteFunc(dr.notes, func(n completeness.Note) bool { return n.Field == supplier.FieldState })
	}
	dr.details = d
	return dr
}

// joinAddress joins the non-empty parts, trimmed, by ", ".
func joinAddress(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, ", ")
}

// fieldOfMember is the field a row member feeds: the address parts feed the address; every other
// member is its own field.
func fieldOfMember(member string) string {
	switch member {
	case "address_1", "address_2", "address_3", "city", "pincode":
		return supplier.FieldAddress
	}
	return member
}
