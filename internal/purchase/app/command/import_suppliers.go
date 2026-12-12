package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	ChunkID   uuid.UUID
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

// Handle lands the chunk and answers every row's outcome, in row order. A commit without a command id
// is bulkimport.ErrCommandIDRequired, refused before anything is read; a dry run or a commit then
// is checked again here (the port checked it and spent the company's bulk budget first). A record or a key another import
// took under the commit is bulkimport.ErrConflict, and nothing of the chunk is written.
func (h ImportSuppliersHandler) Handle(ctx context.Context, cmd ImportSuppliersCommand) (bulkimport.LandingResult, error) {
	if cmd.Retry != nil {
		return h.retry(ctx, cmd)
	}
	if err := bulkimport.CheckStart(bulkimport.Start{Actor: cmd.Actor,
		ImportID: cmd.Request.ImportID, DryRun: cmd.Request.DryRun, CommandID: cmd.CommandID}); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import suppliers: %w", err)
	}
	now := h.now()
	var out []bulkimport.Landed
	var err error
	if cmd.Request.DryRun {
		out, _, _, err = h.decide(ctx, cmd.TenantID, cmd.Actor, cmd.Request, false, now)
		bulkimport.ForDryRun(out)
	} else {
		err = h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
			var lerr error
			out, lerr = h.land(ctx, cmd, cmd.Request, nil, now)
			return lerr
		})
	}
	if err = asConflict(err); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: cmd.Request.ImportID, Rows: out}, nil
}

// asConflict maps what two commits racing for one record or key raise to the bulk contract's conflict.
func asConflict(err error) error {
	if errors.Is(err, supplier.ErrGSTINTaken) || errors.Is(err, supplier.ErrSourceKeyTaken) {
		return fmt.Errorf("import suppliers: %w", bulkimport.ErrConflict)
	}
	return err
}

// retry lands the held rows cmd.Retry names, under the import that held them (design §4.2.3): each row
// is read through the inbox's query and refused when it is missing, closed, of another version or no row of
// the kind; the payloads are the rows, landed as one retry chunk in the handler's own transaction.
func (h ImportSuppliersHandler) retry(ctx context.Context, cmd ImportSuppliersCommand) (bulkimport.LandingResult, error) {
	if err := completeness.CheckAuthor(authorOf(cmd.Actor), cmd.Actor.OperatorPersonID); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import suppliers: %w", err)
	}
	req, err := h.heldRows(ctx, cmd)
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	var out []bulkimport.Landed
	err = h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		var lerr error
		out, lerr = h.land(ctx, cmd, req, cmd.Retry, h.now())
		return lerr
	})
	if err = asConflict(err); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: req.ImportID, Rows: out}, nil
}

// heldRows reads the rows of a retry into the chunk they land as: every row open, at the version asked,
// of this kind, of one import, its payload strictly a [ImportSupplierRow].
func (h ImportSuppliersHandler) heldRows(ctx context.Context, cmd ImportSuppliersCommand) (bulkimport.LandingRequest[ImportSupplierRow], error) {
	req := bulkimport.LandingRequest[ImportSupplierRow]{}
	if len(cmd.Retry.Rows) == 0 || len(cmd.Retry.Rows) > bulkimport.MaxRows {
		return req, fmt.Errorf("import suppliers: retry: %w", ErrHeldRowNotFound)
	}
	for _, ref := range cmd.Retry.Rows {
		v, err := h.held.HeldRow(ctx, cmd.TenantID, ref.RowID)
		switch {
		case err != nil:
			return req, fmt.Errorf("import suppliers: retry: %w", err)
		case v.Kind != bulkimport.KindSuppliers:
			return req, fmt.Errorf("import suppliers: retry: %w", ErrHeldRowNotFound)
		case !v.Open:
			return req, fmt.Errorf("import suppliers: retry: %w", ErrHeldRowClosed)
		case v.Version != ref.Version:
			return req, fmt.Errorf("import suppliers: retry: %w", ErrHeldRowMoved)
		case req.ImportID != uuid.Nil && req.ImportID != v.ImportID:
			return req, fmt.Errorf("import suppliers: retry: the rows are of two imports: %w", ErrHeldRowNotFound)
		}
		row, err := decodeHeldRow(v.Payload)
		if err != nil {
			return req, fmt.Errorf("import suppliers: retry: %w", err)
		}
		req.ImportID = v.ImportID
		req.Rows = append(req.Rows, row)
	}
	return req, nil
}

// decodeHeldRow reads a held payload strictly into a row: an unknown member, or text that is no row, is
// [ErrHeldPayloadInvalid].
func decodeHeldRow(payload json.RawMessage) (ImportSupplierRow, error) {
	var row ImportSupplierRow
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&row); err != nil {
		return ImportSupplierRow{}, fmt.Errorf("%w: %w", ErrHeldPayloadInvalid, err)
	}
	return row, nil
}

// authorOf is the importing member as text, empty for an operator.
func authorOf(a bulkimport.Actor) string {
	if a.MembershipID == uuid.Nil {
		return ""
	}
	return a.MembershipID.String()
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
		retried = retriedRows(retry.Rows, out)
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

// retriedRows is how each retried row landed, as the chunk event states it: the inbox applies the outcome
// of a row still to fix only at the version the retry read (a later edit or dismissal wins).
func retriedRows(refs []bulkimport.RowRef, out []bulkimport.Landed) []bulkimport.RetriedRow {
	rows := make([]bulkimport.RetriedRow, len(refs))
	for i, ref := range refs {
		rows[i] = bulkimport.RetriedRow{RowID: ref.RowID, Version: ref.Version, State: out[i].State,
			Reasons: out[i].Reasons, WaitingFor: bulkimport.WaitingFor(out[i].Reasons)}
	}
	return rows
}

// chunkEvent is the chunk's one SuppliersImportedV1: its facts and the suppliers it made.
func chunkEvent(tenantID tenant.ID, facts bulkimport.ChunkFacts, made []*supplier.Supplier) (integrationevents.SuppliersImportedV1, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return integrationevents.SuppliersImportedV1{}, fmt.Errorf("import suppliers: tenant id: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(made))
	for _, s := range made {
		id, err := uuid.Parse(s.ID().String())
		if err != nil {
			return integrationevents.SuppliersImportedV1{}, fmt.Errorf("import suppliers: supplier id: %w", err)
		}
		ids = append(ids, id)
	}
	return integrationevents.SuppliersImportedV1{ChunkFacts: facts, TenantIDClaim: tid, SupplierIDs: ids}, nil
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
	there, err := h.suppliers.ListIDsBySourceKeys(ctx, tenantID, keys)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import suppliers: known keys: %w", err)
	}
	// The record says the key is there, whoever landed it: a key an earlier chunk of this very import landed is
	// already there too (the repeat in the workbook is only a key not yet landed). So the import a found key
	// names is no import's id, as bulkimport.Triage reads it.
	anyImport := uuid.Max
	known := make(map[string]bulkimport.Known, len(there))
	for k, id := range there {
		known[k] = bulkimport.Known{RecordID: id.String(), ImportID: anyImport}
	}
	// A retry lands a row its import held: a key that import landed since (another row of it) is already
	// there, not a repeat in the workbook.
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
// record), or the earlier active row of the chunk that lands it (that row). The rule is
// [supplier.GSTINClashes], the one create and update keep.
func clashReason(c supplier.Clash) bulkimport.Reason {
	if !c.Live.IsZero() {
		return bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: supplier.FieldGSTIN, RecordID: c.Live.String()}
	}
	return bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: supplier.FieldGSTIN,
		Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: c.FirstKey}}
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
// supplier cannot keep. Every note quotes the cell as the file had it. A name over its bound, and
// a row left with no state, are to fix.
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
	if d.StateCode == "" {
		dr.problems = append(dr.problems, bulkimport.Reason{Code: bulkimport.CodeRequired, Field: supplier.FieldState})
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
