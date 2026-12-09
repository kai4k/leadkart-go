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
// requires one. Retry marks a retry from the Import inbox: it runs as one step of the inbox's own
// transaction (pg.ErrNoActiveTx without one), holds nothing and its event says so.
type ImportSuppliersCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportSupplierRow]
	CommandID uuid.UUID
	Retry     bool
}

// ImportEventEnqueuer writes the chunk events no aggregate carries to the outbox, in the transaction on
// ctx (adapters.OutboxEnqueuer).
type ImportEventEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// ImportSuppliersHandler lands a chunk of the Suppliers sheet row by row (ADR 0081): every row ends
// created, incomplete (its kind's licences missing: [supplier.Supplier.MissingFields], which block only
// receiving goods), already there, or to fix. bulkimport.Triage applies rules 1 to 3; this handler
// rule 4 (an active row whose GSTIN a live supplier holds under another key clashes, and so does a
// repeat of an active row's GSTIN in the chunk; an inactive row never clashes) and rules 6 and 7
// (values it cannot keep are dropped with a note, by [supplier.NormaliseImport], which every row
// answers, a to-fix row too; a supplier with no state is to fix). An import never goes through a
// hand-made supplier's licence refusal: a missing licence lands the row incomplete.
//
// A dry run reads only. A commit is one tenant transaction: the created and incomplete suppliers in
// one statement, then one bulkimport.Ledger.Land (the rows' claims, then the to-fix rows held in the
// Import inbox), then ONE SuppliersImportedV1. A retry from the inbox does the same inside the
// caller's transaction and holds nothing.
type ImportSuppliersHandler struct {
	uow        pg.TenantUnitOfWork
	suppliers  supplier.Repository
	ledger     bulkimport.Ledger
	events     ImportEventEnqueuer
	budget     bulkimport.Limiter
	now        func() time.Time
	newID      func() supplier.ID
	newChunkID func() uuid.UUID
}

// NewImportSuppliersHandler wires the handler; every dependency is required (a nil now is time.Now).
func NewImportSuppliersHandler(uow pg.TenantUnitOfWork, suppliers supplier.Repository, ledger bulkimport.Ledger, events ImportEventEnqueuer,
	budget bulkimport.Limiter, now func() time.Time, newID func() supplier.ID, newChunkID func() uuid.UUID,
) ImportSuppliersHandler {
	if uow == nil || suppliers == nil || ledger == nil || events == nil || budget == nil || newID == nil || newChunkID == nil {
		panic("command: NewImportSuppliersHandler all dependencies required")
	}
	if now == nil {
		now = time.Now
	}
	return ImportSuppliersHandler{uow: uow, suppliers: suppliers, ledger: ledger, events: events, budget: budget, now: now,
		newID: newID, newChunkID: newChunkID}
}

// Handle lands the chunk and answers every row's outcome, in row order. A commit without a command id
// is bulkimport.ErrCommandIDRequired, refused before anything is read; a dry run or a commit then
// spends the company's bulk budget (*bulkimport.RateLimitedError). A record or a key another import
// took under the commit is bulkimport.ErrConflict, and nothing of the chunk is written.
func (h ImportSuppliersHandler) Handle(ctx context.Context, cmd ImportSuppliersCommand) (bulkimport.LandingResult, error) {
	if err := completeness.CheckAuthor(membershipOf(cmd.Actor).String(), cmd.Actor.OperatorPersonID); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import suppliers: %w", err)
	}
	switch {
	case cmd.Retry:
		if err := pg.RequireTx(ctx); err != nil {
			return bulkimport.LandingResult{}, fmt.Errorf("import suppliers: retry: %w", err)
		}
	case !cmd.Request.DryRun && cmd.CommandID == uuid.Nil:
		return bulkimport.LandingResult{}, fmt.Errorf("import suppliers: %w", bulkimport.ErrCommandIDRequired)
	default:
		if err := bulkimport.Spend(h.budget, tenancy.ID(cmd.TenantID.String())); err != nil {
			return bulkimport.LandingResult{}, err
		}
	}
	now := h.now()
	var out []bulkimport.Landed
	var err error
	switch {
	case cmd.Retry:
		out, err = h.land(ctx, cmd, now)
	case cmd.Request.DryRun:
		out, _, _, err = h.decide(ctx, cmd, now)
		forgetNewIDs(out)
	default:
		err = h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
			var lerr error
			out, lerr = h.land(ctx, cmd, now)
			return lerr
		})
	}
	if errors.Is(err, supplier.ErrGSTINTaken) {
		err = fmt.Errorf("import suppliers: %w", bulkimport.ErrConflict)
	}
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: cmd.Request.ImportID, Rows: out}, nil
}

// forgetNewIDs drops the ids a dry run minted: it created nothing. An already-there row keeps its record.
func forgetNewIDs(rows []bulkimport.Landed) {
	for i := range rows {
		if rows[i].State == bulkimport.StateCreated || rows[i].State == bulkimport.StateIncomplete {
			rows[i].ID = ""
		}
	}
}

// land writes what decide judged, in the transaction on ctx: the new suppliers, the ledger's one Land
// (no holds on a retry) and the chunk's event.
func (h ImportSuppliersHandler) land(ctx context.Context, cmd ImportSuppliersCommand, now time.Time) ([]bulkimport.Landed, error) {
	out, made, holds, err := h.decide(ctx, cmd, now)
	if err != nil {
		return nil, err
	}
	if err := h.suppliers.AddMany(ctx, cmd.TenantID, made); err != nil {
		return nil, err
	}
	l := bulkimport.Landing{Claims: map[string]string{}}
	for _, row := range out {
		if row.State == bulkimport.StateCreated || row.State == bulkimport.StateIncomplete {
			l.Claims[row.SourceKey] = row.ID
		}
	}
	if !cmd.Retry {
		l.Holds = holds
	}
	tid := tenancy.ID(cmd.TenantID.String())
	failed, err := h.ledger.Land(ctx, tid, cmd.Request.ImportID, bulkimport.KindSuppliers, cmd.Actor, l)
	if err != nil {
		return nil, err
	}
	ev, err := chunkEvent(cmd, out, made, failed, h.newChunkID(), now)
	if err != nil {
		return nil, err
	}
	if err := h.events.EnqueueInTx(ctx, ev); err != nil {
		return nil, fmt.Errorf("import suppliers: enqueue: %w", err)
	}
	return out, nil
}

// chunkEvent is the chunk's one SuppliersImportedV1: its counts, its author and the suppliers it made.
func chunkEvent(cmd ImportSuppliersCommand, out []bulkimport.Landed, made []*supplier.Supplier, failed int, chunk uuid.UUID, now time.Time,
) (integrationevents.SuppliersImportedV1, error) {
	tid, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return integrationevents.SuppliersImportedV1{}, fmt.Errorf("import suppliers: tenant id: %w", err)
	}
	created, incomplete, alreadyThere, _ := bulkimport.Tally(out)
	if cmd.Retry {
		failed = 0
	}
	ids := make([]uuid.UUID, 0, len(made))
	for _, s := range made {
		id, err := uuid.Parse(s.ID().String())
		if err != nil {
			return integrationevents.SuppliersImportedV1{}, fmt.Errorf("import suppliers: supplier id: %w", err)
		}
		ids = append(ids, id)
	}
	return integrationevents.SuppliersImportedV1{
		ChunkFacts: bulkimport.ChunkFacts{ImportID: cmd.Request.ImportID, ChunkID: chunk, Kind: bulkimport.KindSuppliers,
			FileName: cmd.Request.FileName, ActorMembershipID: cmd.Actor.MembershipID, OperatorPersonID: cmd.Actor.OperatorPersonID,
			Created: created + incomplete, Incomplete: incomplete, AlreadyThere: alreadyThere, Failed: failed, Retry: cmd.Retry,
			LastChunk: cmd.Request.LastChunk, At: now.UTC()},
		TenantIDClaim: tid, SupplierIDs: ids,
	}, nil
}

// decide judges every row of the chunk (rules 1 to 7) and builds the suppliers of the rows that land,
// in row order, and the to-fix rows as the inbox would hold them. It reads only.
func (h ImportSuppliersHandler) decide(ctx context.Context, cmd ImportSuppliersCommand, now time.Time) ([]bulkimport.Landed, []*supplier.Supplier, []bulkimport.Held, error) {
	rows := cmd.Request.Rows
	keys := make([]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, r.Key)
	}
	known, err := h.ledger.Known(ctx, tenancy.ID(cmd.TenantID.String()), bulkimport.KindSuppliers, keys)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import suppliers: known keys: %w", err)
	}
	// A retry lands a row its import held: a key that import claimed since (another row of it) is already
	// there, not a repeat in the workbook.
	importID := cmd.Request.ImportID
	if cmd.Retry {
		importID = uuid.Nil
	}
	out := bulkimport.Triage(bulkimport.KindSuppliers, importID, rows, known, cmd.Request.AssumeKeys[bulkimport.KindSuppliers])
	drafts := make([]supplierDraft, len(rows))
	var gstins []string
	for i, r := range rows {
		if out[i].State == "" {
			drafts[i] = readSupplierRow(r)
			if g := drafts[i].details.GSTIN; g != "" {
				gstins = append(gstins, g)
			}
		}
	}
	live, err := h.suppliers.ListLiveGSTINs(ctx, cmd.TenantID, gstins)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import suppliers: live gstins: %w", err)
	}
	firstOf := map[string]string{} // a GSTIN → the key of the chunk's active row that landed it
	var made []*supplier.Supplier
	for i := range rows {
		if out[i].State != "" {
			continue
		}
		d := drafts[i]
		var reasons []bulkimport.Reason
		if !d.inactive {
			reasons = clashes(d.details.GSTIN, live, firstOf)
		}
		reasons = append(reasons, d.problems...)
		if len(reasons) > 0 {
			out[i].State, out[i].Reasons, out[i].Notes = bulkimport.StateToFix, reasons, d.notes
			continue
		}
		s, err := supplier.NewImported(supplier.NewInput{ID: h.newID(), TenantID: cmd.TenantID,
			Actor: membershipOf(cmd.Actor), Operator: cmd.Actor.OperatorPersonID, Details: d.details, Now: now, Inactive: d.inactive})
		if err != nil {
			return nil, nil, nil, fmt.Errorf("import suppliers: row %d: %w", i, err)
		}
		if g := d.details.GSTIN; g != "" && !d.inactive {
			firstOf[g] = rows[i].Key
		}
		made = append(made, s)
		out[i].ID, out[i].Notes, out[i].MissingFields = s.ID().String(), d.notes, s.MissingFields()
		out[i].State = bulkimport.StateCreated
		if len(out[i].MissingFields) > 0 {
			out[i].State = bulkimport.StateIncomplete
		}
	}
	holds, err := holdToFix(rows, out)
	if err != nil {
		return nil, nil, nil, err
	}
	return out, made, holds, nil
}

// clashes is rule 4 for an active row's GSTIN: a live supplier of the company holds it (that record),
// or an earlier active row of the chunk landed it (that row). An inactive row never clashes, and never
// blocks a later row: the live-GSTIN index is WHERE is_active (owner ruling, Task 6 review m4).
func clashes(gstin string, live map[string]supplier.ID, firstOf map[string]string) []bulkimport.Reason {
	if gstin == "" {
		return nil
	}
	if id, ok := live[gstin]; ok {
		return []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: supplier.FieldGSTIN, RecordID: id.String()}}
	}
	if key, ok := firstOf[gstin]; ok {
		return []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: supplier.FieldGSTIN,
			Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: key}}}
	}
	return nil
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
		dr.notes = append(dr.notes, supplier.DroppedNote(field, completeness.NoteInvalid, original))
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

// holdToFix is the chunk's to-fix rows as the Import inbox keeps them (the row as sent, marshalled
// once, and its reasons), each noting the members its held copy loses (U+0000, which the inbox's hold
// removes: bulkimport.HeldPayload) unless its reasons or notes name that NUL already, a dry run's rows
// too, so a dry run answers as its commit will.
func holdToFix(rows []ImportSupplierRow, out []bulkimport.Landed) ([]bulkimport.Held, error) {
	var hs []bulkimport.Held
	for i := range out {
		if out[i].State != bulkimport.StateToFix {
			continue
		}
		payload, notes, err := bulkimport.HeldPayload(rows[i])
		if err != nil {
			return nil, fmt.Errorf("import suppliers: row %d payload: %w", i, err)
		}
		for _, n := range notes {
			if !names(out[i], fieldOfMember(n.Field)) {
				out[i].Notes = append(out[i].Notes, completeness.Note{Field: fieldOfMember(n.Field), Code: n.Code})
			}
		}
		hs = append(hs, bulkimport.Held{SourceKey: out[i].SourceKey, Payload: payload, Reasons: out[i].Reasons})
	}
	return hs, nil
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

// names reports whether a row's reasons or notes name field.
func names(l bulkimport.Landed, field string) bool {
	return slices.ContainsFunc(l.Reasons, func(r bulkimport.Reason) bool { return r.Field == field }) ||
		slices.ContainsFunc(l.Notes, func(n completeness.Note) bool { return n.Field == field })
}
