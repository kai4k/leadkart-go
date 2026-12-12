package command

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/sellability"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// ImportBatchRow is one row of a batches import chunk (workbook v1, the Batches sheet), as the
// browser sends it: every value is the cell's text. ProductKey is the source key of the batch's
// product (a products row); ManufacturerKey the source key of its maker (a suppliers row).
type ImportBatchRow struct {
	Key                        string `json:"source_key"`
	ProductKey                 string `json:"product_key"`
	BatchNumber                string `json:"batch_number"`
	Expiry                     string `json:"expiry,omitzero"`
	ManufactureDate            string `json:"manufacture_date,omitzero"`
	MRP                        string `json:"mrp,omitzero"`
	PurchasePrice              string `json:"purchase_price,omitzero"`
	OpeningStock               string `json:"opening_stock,omitzero"`
	ManufacturerName           string `json:"manufacturer_name,omitzero"`
	ManufacturerKey            string `json:"manufacturer_key,omitzero"`
	ManufacturingLicenceNumber string `json:"manufacturing_licence_number,omitzero"`
}

// SourceKey is the row's source key ([bulkimport.Keyed]).
func (r ImportBatchRow) SourceKey() string { return r.Key }

// Label is the row's batch number ([bulkimport.Keyed]).
func (r ImportBatchRow) Label() string { return r.BatchNumber }

// LabelField names the batch number as the row's label ([bulkimport.LabelFielder]).
func (r ImportBatchRow) LabelField() string { return importFieldBatchNumber }

// ImportBatchesCommand is one chunk of a batches import, as [ImportProductsCommand].
type ImportBatchesCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportBatchRow]
	CommandID uuid.UUID
	Retry     bool
}

// The batch row fields the import judges, as the answer names them.
const (
	importFieldProductKey   = "product_key"
	importFieldBatchNumber  = "batch_number"
	importFieldOpeningStock = "opening_stock"
)

// ImportBatchesHandler lands one chunk of batches row by row (ADR 0081): a row whose product landed
// (or, on a dry run, is assumed to land) and whose batch number is new under that product is
// created, incomplete when a printed field is missing, with its opening stock taken in as one
// inbound movement; a row to fix is held in the Import inbox, waiting for its product when that
// has not landed yet. A dry run answers the same and writes nothing.
type ImportBatchesHandler struct {
	d             importDeps
	batches       batch.Repository
	movements     stockmovement.Repository
	policy        sellability.PolicyReader
	newBatchID    func() batch.ID
	newMovementID func() stockmovement.ID
}

// NewImportBatchesHandler wires the handler; every dependency is required (a nil now is time.Now).
func NewImportBatchesHandler(uow pg.UnitOfWork, batches batch.Repository, movements stockmovement.Repository, policy sellability.PolicyReader,
	suppliers SupplierFactsReader, ledger bulkimport.Ledger, events OutboxEnqueuer, budget bulkimporthttp.Limiter,
	now func() time.Time, newBatchID func() batch.ID, newMovementID func() stockmovement.ID, newChunkID func() uuid.UUID,
) ImportBatchesHandler {
	if now == nil {
		now = time.Now
	}
	d := importDeps{uow: uow, ledger: ledger, suppliers: suppliers, events: events, budget: budget, now: now, newChunkID: newChunkID}
	d.check("NewImportBatchesHandler")
	if batches == nil || movements == nil || policy == nil || newBatchID == nil || newMovementID == nil {
		panic("command: NewImportBatchesHandler all dependencies required")
	}
	return ImportBatchesHandler{d: d, batches: batches, movements: movements, policy: policy, newBatchID: newBatchID, newMovementID: newMovementID}
}

// Handle lands the chunk and answers every row's state, in row order (with the record ids on a
// commit). Errors as [ImportProductsHandler.Handle]; nothing is written then.
func (h ImportBatchesHandler) Handle(ctx context.Context, cmd ImportBatchesCommand) (bulkimport.LandingResult, error) {
	req := cmd.Request
	c := metaOf(cmd.TenantID, cmd.Actor, req, cmd.CommandID, cmd.Retry)
	return runChunk(ctx, h.d, "import batches", c, req.Rows,
		func(ctx context.Context) ([]bulkimport.Landed, []batchDraft, error) { return h.judge(ctx, c, req) },
		func(ctx context.Context, res []bulkimport.Landed, drafts []batchDraft, holds []bulkimport.Held) error {
			return h.write(ctx, c, res, drafts, holds)
		},
		batch.ErrBatchNumberTaken)
}

// batchDraft is a row being judged: its product (the record, or on a dry run the assumed key's
// placeholder), its opening stock, the batch and movement it builds, the earlier row of the chunk
// whose number it repeats under the same product (-1 for none), and on a dry run the maker fields an
// assumed supplier fills on commit.
type batchDraft struct {
	productID   product.ID
	assumed     bool
	stock       int64
	b           *batch.Batch
	opening     *stockmovement.Movement
	clashesWith int
	makerFills  []string
}

func (d batchDraft) clashIndex() int { return d.clashesWith }
func (d batchDraft) built() bool     { return d.b != nil }

// assumedProduct stands in for a product a dry run assumes an earlier chunk lands: the batch is
// built (for its gaps) and never written.
const assumedProduct = product.ID("00000000-0000-0000-0000-000000000000")

// judge decides every row: the shared triage, the parent product, the batch rules.
func (h ImportBatchesHandler) judge(ctx context.Context, c chunkMeta, req bulkimport.LandingRequest[ImportBatchRow]) ([]bulkimport.Landed, []batchDraft, error) {
	keys := make([]string, len(req.Rows))
	productKeys := make([]string, 0, len(req.Rows))
	for i, r := range req.Rows {
		keys[i] = r.Key
		if k := trimmed(r.ProductKey); k != "" {
			productKeys = append(productKeys, k)
		}
	}
	known, err := h.d.known(ctx, c.tenantID, bulkimport.KindBatches, keys)
	if err != nil {
		return nil, nil, err
	}
	var assumed []string
	if c.dryRun {
		assumed = req.AssumeKeys[bulkimport.KindBatches]
	}
	res := bulkimport.Triage(bulkimport.KindBatches, bulkimport.TriageImport(req.ImportID, c.retry), req.Rows, known, assumed)
	parents, err := h.parents(ctx, c, req, productKeys)
	if err != nil {
		return nil, nil, err
	}
	drafts := make([]batchDraft, len(req.Rows))
	var refs []makerRef
	for i, r := range req.Rows {
		drafts[i].clashesWith = -1
		if res[i].State != "" {
			continue
		}
		if reason, bad := h.parentAndStock(parents, r, &drafts[i]); bad {
			toFix(res, i, reason)
			continue
		}
		refs = append(refs, makerRef{key: trimmed(r.ManufacturerKey), name: trimmed(r.ManufacturerName)})
	}
	if err := h.clashes(ctx, c.tenantID, req.Rows, res, drafts); err != nil {
		return nil, nil, err
	}
	versioned, err := h.policy.ReadPolicy(ctx, c.tenantID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the company policy: %w", err)
	}
	var assumedMakers []string
	if c.dryRun {
		assumedMakers = req.AssumeKeys[bulkimport.KindSuppliers]
	}
	maker, err := h.d.makers(ctx, c.tenantID, refs, assumedMakers)
	if err != nil {
		return nil, nil, err
	}
	w := sellability.FromPolicy(versioned.Policy, h.d.now())
	for i, r := range req.Rows {
		if res[i].State != "" {
			continue
		}
		notes, err := h.build(c, w, r, maker, &drafts[i])
		if err != nil {
			return nil, nil, fmt.Errorf("row %d: %w", i, err)
		}
		gaps := withoutFields(drafts[i].b.MissingFields(), drafts[i].makerFills)
		res[i].State, res[i].ID, res[i].MissingFields, res[i].Notes = landedState(gaps), drafts[i].b.ID().String(), gaps, notes
	}
	return res, drafts, nil
}

// withoutFields is gaps without the ones of fields.
func withoutFields(gaps []completeness.Gap, fields []string) []completeness.Gap {
	if len(fields) == 0 {
		return gaps
	}
	out := gaps[:0:0]
	for _, g := range gaps {
		if !slices.Contains(fields, g.Field) {
			out = append(out, g)
		}
	}
	return out
}

// parents is how the chunk's product keys link: the products earlier imports landed, and on a dry
// run the keys the importer assumes an earlier chunk lands.
func (h ImportBatchesHandler) parents(ctx context.Context, c chunkMeta, req bulkimport.LandingRequest[ImportBatchRow], keys []string) (bulkimport.Parents, error) {
	known, err := h.d.known(ctx, c.tenantID, bulkimport.KindProducts, keys)
	if err != nil {
		return bulkimport.Parents{}, err
	}
	p := bulkimport.Parents{Resolved: make(map[string]string, len(known)), Assumed: map[string]bool{}}
	for k, v := range known {
		p.Resolved[k] = v.RecordID
	}
	if c.dryRun {
		for _, k := range req.AssumeKeys[bulkimport.KindProducts] {
			p.Assumed[k] = true
		}
	}
	return p, nil
}

// parentAndStock links the row's product and reads its opening stock into d; bad is true with the
// reason the row is to fix.
func (h ImportBatchesHandler) parentAndStock(parents bulkimport.Parents, r ImportBatchRow, d *batchDraft) (bulkimport.Reason, bool) {
	pk := trimmed(r.ProductKey)
	if pk == "" {
		return bulkimport.Reason{Code: bulkimport.CodeRequired, Field: importFieldProductKey}, true
	}
	id, waiting := parents.Link(bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: pk})
	if waiting != nil {
		reason := *waiting
		reason.Field = importFieldProductKey
		return reason, true
	}
	d.productID, d.assumed = product.ID(id), id == ""
	if d.assumed {
		d.productID = assumedProduct
	}
	if reason, bad := bulkimport.TextReason(importFieldBatchNumber, trimmed(r.BatchNumber), batch.BatchNumberMaxLen); bad {
		return reason, true
	}
	v := trimmed(r.OpeningStock)
	if v == "" {
		return bulkimport.Reason{}, false
	}
	n, whole := bulkimport.ParseWhole(v)
	if !whole {
		if _, number := bulkimport.ParseRupees(v); number {
			return bulkimport.Reason{Code: bulkimport.CodeNotWhole, Field: importFieldOpeningStock}, true
		}
		return bulkimport.Reason{Code: bulkimport.CodeInvalid, Field: importFieldOpeningStock}, true
	}
	d.stock = n
	return bulkimport.Reason{}, false
}

// clashes marks to fix every row whose batch number its product already holds (rule 4) or an
// earlier row of the chunk takes under the same product.
func (h ImportBatchesHandler) clashes(ctx context.Context, tid tenant.ID, rows []ImportBatchRow, res []bulkimport.Landed, drafts []batchDraft) error {
	var asked []batch.NumberKey
	for i, r := range rows {
		if res[i].State == "" && !drafts[i].assumed {
			asked = append(asked, batch.NumberKey{ProductID: drafts[i].productID, BatchNumber: trimmed(r.BatchNumber)})
		}
	}
	held := map[batch.NumberKey]batch.ID{}
	if len(asked) > 0 {
		var err error
		if held, err = h.batches.ListIDsByNumber(ctx, tid, asked); err != nil {
			return fmt.Errorf("read the held batch numbers: %w", err)
		}
	}
	type chunkKey struct{ product, number string }
	first := map[chunkKey]int{}
	for i, r := range rows {
		if res[i].State != "" {
			continue
		}
		number := trimmed(r.BatchNumber)
		if id, ok := held[batch.NumberKey{ProductID: drafts[i].productID, BatchNumber: number}]; ok && !drafts[i].assumed {
			toFix(res, i, bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: importFieldBatchNumber, RecordID: id.String()})
			continue
		}
		k := chunkKey{product: trimmed(r.ProductKey), number: number}
		if j, ok := first[k]; ok {
			toFix(res, i, bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: importFieldBatchNumber,
				Ref: &bulkimport.Ref{Kind: bulkimport.KindBatches, SourceKey: rows[j].Key}})
			drafts[i].clashesWith = j
			continue
		}
		first[k] = i
	}
	return nil
}

// build reads the row's printed values, links its maker and builds the batch with its opening
// stock into d, answering the notes of every value it dropped or changed.
func (h ImportBatchesHandler) build(c chunkMeta, w sellability.Window, r ImportBatchRow, maker func(makerRef) (SupplierFact, makerLink), d *batchDraft) ([]completeness.Note, error) {
	spec, notes := batchSpec(w, r)
	f, link := maker(makerRef{key: trimmed(r.ManufacturerKey), name: trimmed(r.ManufacturerName)})
	linkMaker(&spec, f, link, d)
	spec, dropped := batch.NormaliseImport(spec)
	notes = append(notes, dropped...)
	m, op := c.author()
	now := h.d.now()
	b, err := batch.NewImported(h.newBatchID(), d.productID, c.tenantID, m, op, spec, now)
	if err != nil {
		return nil, err
	}
	d.b = b
	stock, original := d.stock, trimmed(r.OpeningStock)
	switch {
	case stock < 0:
		notes = append(notes, note(importFieldOpeningStock, NoteNegativeStockZeroed, original))
		return notes, nil
	case stock == 0:
		return notes, nil
	case b.IsPastPrintedExpiry(w.Today):
		notes = append(notes, note(importFieldOpeningStock, NoteExpiredNoStock, original))
		return notes, nil
	}
	if err := b.ApplyMovement(batch.MovementInbound, stock, now, w.Today); err != nil {
		return nil, fmt.Errorf("opening stock: %w", err)
	}
	ref := c.sourceReference()
	d.opening, err = stockmovement.NewImported(h.newMovementID(), stockmovement.Spec{
		BatchID: b.ID(), ProductID: b.ProductID(), TenantID: b.TenantID(), Type: batch.MovementInbound,
		Quantity: stock, QuantityOnHandAfter: b.QuantityOnHand(), Reason: OpeningStockReason, ActorMembershipID: m,
		SourceReference: &ref,
	}, op, now)
	if err != nil {
		return nil, fmt.Errorf("opening stock movement: %w", err)
	}
	return notes, nil
}

// linkMaker links the batch's maker into spec. A supplier of the company is the batch's supplier;
// an empty printed name takes its name, and an empty licence takes its manufacturing licence only
// beside its own name (the printed one empty or the same, case ignored): a licence never lands
// beside another maker's name. On a dry run, a supplier the importer assumes lands fills on commit
// what it would fill now, as far as can be known: with no printed name, the name and the licence.
func linkMaker(spec *batch.ImportSpec, f SupplierFact, link makerLink, d *batchDraft) {
	switch link {
	case makerLanded:
		spec.SupplierID = f.ID
		sameMaker := spec.ManufacturerName == "" || strings.EqualFold(spec.ManufacturerName, f.Name)
		if spec.ManufacturerName == "" {
			spec.ManufacturerName = f.Name
		}
		if sameMaker && spec.ManufacturingLicenceNumber == "" {
			spec.ManufacturingLicenceNumber = f.MfgLicence
		}
	case makerAssumed:
		if spec.ManufacturerName == "" {
			d.makerFills = []string{batch.FieldManufacturerName, batch.FieldManufacturingLicenceNumber}
		}
	}
}

// batchSpec reads a row's printed values into the import spec, noting each it cannot take: an
// expiry that is not YYYY-MM, a manufacture date that is not a date or is after the business day,
// an amount that is not rupees.
func batchSpec(w sellability.Window, r ImportBatchRow) (batch.ImportSpec, []completeness.Note) {
	var notes []completeness.Note
	spec := batch.ImportSpec{
		BatchNumber: trimmed(r.BatchNumber), ManufacturerName: trimmed(r.ManufacturerName),
		ManufacturingLicenceNumber: trimmed(r.ManufacturingLicenceNumber),
	}
	if v := trimmed(r.Expiry); v != "" {
		if e, ok := bulkimport.ParseMonth(v); ok {
			spec.ExpiryDate = e
		} else {
			notes = append(notes, note(batch.FieldExpiryDate, completeness.NoteInvalid, v))
		}
	}
	if v := trimmed(r.ManufactureDate); v != "" {
		switch m, ok := bulkimport.ParseDate(v); {
		case !ok:
			notes = append(notes, note(batch.FieldManufactureDate, completeness.NoteInvalid, v))
		case checkManufactureDate(m, w) != nil:
			notes = append(notes, note(batch.FieldManufactureDate, NoteInFuture, v))
		default:
			spec.ManufactureDate = m
		}
	}
	for _, a := range []struct {
		field, in string
		dst       **int64
	}{{batch.FieldMRP, r.MRP, &spec.MRPPaise}, {batch.FieldPurchasePrice, r.PurchasePrice, &spec.PurchasePricePaise}} {
		v := trimmed(a.in)
		if v == "" {
			continue
		}
		paise, ok := bulkimport.ParseRupees(v)
		if !ok || paise < 0 {
			notes = append(notes, note(a.field, completeness.NoteInvalid, v))
			continue
		}
		*a.dst = &paise
	}
	return spec, notes
}

// write adds the chunk's new batches and their opening movements, one statement each, then lands
// the chunk.
func (h ImportBatchesHandler) write(ctx context.Context, c chunkMeta, res []bulkimport.Landed, drafts []batchDraft, holds []bulkimport.Held) error {
	var (
		bs []*batch.Batch
		ms []*stockmovement.Movement
	)
	for _, d := range drafts {
		if d.b == nil {
			continue
		}
		bs = append(bs, d.b)
		if d.opening != nil {
			ms = append(ms, d.opening)
		}
	}
	if len(bs) > 0 {
		if err := h.batches.AddMany(ctx, c.tenantID, bs); err != nil {
			return fmt.Errorf("add the batches: %w", err)
		}
	}
	if len(ms) > 0 {
		if err := h.movements.AddMany(ctx, c.tenantID, ms); err != nil {
			return fmt.Errorf("post the opening stock: %w", err)
		}
	}
	return land(ctx, h.d, bulkimport.KindBatches, c, res, holds, func(f bulkimport.ChunkFacts, tid uuid.UUID, ids []uuid.UUID) integrationevents.Event {
		return integrationevents.BatchesImportedV1{ChunkFacts: f, TenantIDClaim: tid, BatchIDs: ids}
	})
}
