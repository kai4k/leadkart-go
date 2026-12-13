package command

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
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

// Label is the row's name for Triage ([bulkimport.Keyed]), never empty: its batch number, else its source
// key, else "batch". A batch number may be missing (MARG's "no batch" row, owner 2026-12-14): the batch lands
// incomplete, its number a gap, and a numberless row held for another reason is told apart in the inbox by
// its source key.
func (r ImportBatchRow) Label() string {
	if n := strings.TrimSpace(r.BatchNumber); n != "" {
		return n
	}
	if k := strings.TrimSpace(r.Key); k != "" {
		return k
	}
	return "batch"
}

// ImportBatchesCommand is one chunk of a batches import, as [ImportProductsCommand].
type ImportBatchesCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportBatchRow]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	ChunkID   uuid.UUID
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
	products      product.Repository
	movements     stockmovement.Repository
	policy        PolicyReader
	newBatchID    func() batch.ID
	newMovementID func() stockmovement.ID
}

// NewImportBatchesHandler wires the handler; every dependency is required (a nil one
// panics). products is read only: a row's product is found by the source key it landed under.
func NewImportBatchesHandler(uow pg.UnitOfWork, batches batch.Repository, products product.Repository, movements stockmovement.Repository, policy PolicyReader,
	suppliers SupplierFactsReader, held HeldRowReader, events OutboxEnqueuer,
	now func() time.Time, newBatchID func() batch.ID, newMovementID func() stockmovement.ID, newChunkID func() uuid.UUID,
) ImportBatchesHandler {
	if now == nil {
		panic("command: NewImportBatchesHandler now required")
	}
	d := importDeps{uow: uow, suppliers: suppliers, held: held, events: events, now: now, newChunkID: newChunkID}
	d.check("NewImportBatchesHandler")
	if batches == nil || products == nil || movements == nil || policy == nil || newBatchID == nil || newMovementID == nil {
		panic("command: NewImportBatchesHandler all dependencies required")
	}
	return ImportBatchesHandler{d: d, batches: batches, products: products, movements: movements, policy: policy, newBatchID: newBatchID, newMovementID: newMovementID}
}

// Handle lands the chunk and answers every row's state, in row order (with the record ids on a
// commit). Errors as [ImportProductsHandler.Handle]; nothing is written then.
func (h ImportBatchesHandler) Handle(ctx context.Context, cmd ImportBatchesCommand) (bulkimport.LandingResult, error) {
	req := cmd.Request
	if err := checkRetryRows(cmd.Retry, len(req.Rows)); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import batches: %w", err)
	}
	c := metaOf(cmd.TenantID, cmd.Actor, req, cmd.CommandID, cmd.Retry, cmd.ChunkID)
	return runChunk(ctx, h.d, "import batches", c, req.Rows,
		func(ctx context.Context) ([]bulkimport.Landed, []batchDraft, error) { return h.judge(ctx, c, req) },
		func(ctx context.Context, res []bulkimport.Landed, drafts []batchDraft, holds []bulkimport.Held) error {
			return h.write(ctx, c, res, drafts, holds)
		},
		batch.ErrBatchNumberTaken, batch.ErrSourceKeyTaken)
}

// batchDraft is a row being judged: its product (the record, or on a dry run the assumed key's
// placeholder), its opening stock, the batch and movement it builds, the earlier row of the chunk
// whose number it repeats under the same product (-1 for none), and on a dry run the maker fields an
// assumed supplier fills on commit, and the note of an opening stock it could not take (a fraction).
type batchDraft struct {
	productID  product.ID
	assumed    bool
	stock      int64
	stockNotes []completeness.Note
	// pendingStock is the opening stock it could not take (a fraction), as the file had it: the batch's gap.
	pendingStock string
	b            *batch.Batch
	opening      *stockmovement.Movement
	clashesWith  int
	makerFills   []string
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
	known, err := h.known(ctx, c.tenantID, keys)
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
	taken, err := c.taken.Confirm(ctx, c.importID, func(ctx context.Context, keys []string) (map[string]bulkimport.Known, error) {
		return h.known(ctx, c.tenantID, keys)
	})
	if err != nil {
		return nil, nil, err
	}
	if err := h.clashes(ctx, c.tenantID, taken, req.Rows, res, drafts); err != nil {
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
	w := batch.SaleWindowFrom(versioned.Policy, h.d.now())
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
		if number := trimmed(r.BatchNumber); number != "" { // a batch without a number takes no natural key
			res[i].Takes = []string{batchNumberKey{product: trimmed(r.ProductKey), number: number}.taken()}
		}
	}
	return res, drafts, nil
}

// known is what earlier imports landed under keys: the batches that carry them (rule 3).
func (h ImportBatchesHandler) known(ctx context.Context, tid tenant.ID, keys []string) (map[string]bulkimport.Known, error) {
	got, err := h.batches.ListIDsBySourceKeys(ctx, tid, keys)
	if err != nil {
		return nil, fmt.Errorf("read the landed batches keys: %w", err)
	}
	out := make(map[string]bulkimport.Known, len(got))
	for k, v := range got {
		out[k] = bulkimport.Known{RecordID: v.ID.String(), ImportID: v.ImportID}
	}
	return out, nil
}

// Retry lands the held rows of retry again, each at the version the caller read, under the import that
// held them and in this module's own transaction (design 2026-12-12 §4.2.3). It is the kind's
// [bulkimporthttp.RetryFunc]. Errors: [bulkimport.ErrHeldRowNotFound], [bulkimport.ErrHeldRowClosed],
// [bulkimport.ErrHeldRowMoved], [bulkimport.ErrHeldPayloadInvalid] and those of Handle.
func (h ImportBatchesHandler) Retry(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
	return retryHeld(ctx, h.d.held, tenant.ID(tid), bulkimport.KindBatches, retry,
		func(ctx context.Context, req bulkimport.LandingRequest[ImportBatchRow], retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, ImportBatchesCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID, Retry: retry, ChunkID: chunkID})
		})
}

// RetryReleased lands the rows a release names as one retry chunk under cmd.ChunkID, reading each again
// from the inbox ([retryReleased]).
func (h ImportBatchesHandler) RetryReleased(ctx context.Context, cmd RetryReleasedCommand) (RetryReleasedResult, error) {
	return retryReleased(ctx, h.d.held, bulkimport.KindBatches, cmd,
		func(ctx context.Context, req bulkimport.LandingRequest[ImportBatchRow], retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, ImportBatchesCommand{TenantID: cmd.TenantID, Actor: cmd.Actor, Request: req, Retry: retry, ChunkID: chunkID})
		})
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
	known := map[string]product.Keyed{}
	if len(keys) > 0 {
		var err error
		if known, err = h.products.ListIDsBySourceKeys(ctx, c.tenantID, keys); err != nil {
			return bulkimport.Parents{}, fmt.Errorf("read the landed products keys: %w", err)
		}
	}
	p := bulkimport.Parents{Resolved: make(map[string]string, len(known)), Assumed: map[string]bool{}}
	for k, v := range known {
		p.Resolved[k] = v.ID.String()
	}
	if c.dryRun {
		for _, k := range req.AssumeKeys[bulkimport.KindProducts] {
			p.Assumed[k] = true
		}
	}
	return p, nil
}

// parentAndStock links the row's product and reads its opening stock into d; bad is true with the
// reason the row is to fix. A fraction of a unit (MARG holds 196.9) is never rounded: the batch lands with
// no stock and a note quoting the value, for a person to set the stock (owner 2026-12-14); text that is
// not a number is a wrong value, to fix.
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
			d.stockNotes = []completeness.Note{note(importFieldOpeningStock, bulkimport.CodeNotWhole, v)}
			d.pendingStock = v
			return bulkimport.Reason{}, false
		}
		return bulkimport.Reason{Code: bulkimport.CodeInvalid, Field: importFieldOpeningStock}, true
	}
	d.stock = n
	return bulkimport.Reason{}, false
}

// clashes marks to fix every row whose batch number its product already holds (rule 4) or an
// earlier row of the chunk takes under the same product; a number an earlier chunk of the import took under
// the same product key (taken) names that chunk's row too (beside the batch on a commit). A row without a
// number takes none and clashes with nothing: its source key is its identity.
func (h ImportBatchesHandler) clashes(ctx context.Context, tid tenant.ID, taken bulkimport.Taken, rows []ImportBatchRow, res []bulkimport.Landed, drafts []batchDraft) error {
	var asked []batch.NumberKey
	for i, r := range rows {
		if res[i].State == "" && !drafts[i].assumed && trimmed(r.BatchNumber) != "" {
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
	first := map[batchNumberKey]int{}
	for i, r := range rows {
		number := trimmed(r.BatchNumber)
		if res[i].State != "" || number == "" {
			continue
		}
		k := batchNumberKey{product: trimmed(r.ProductKey), number: number}
		id, ok := held[batch.NumberKey{ProductID: drafts[i].productID, BatchNumber: number}]
		if !ok || drafts[i].assumed {
			id, ok = "", false
		}
		if earlier := taken.First(bulkimport.KindBatches, k.taken(), id.String()); ok || earlier != nil {
			reason := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: importFieldBatchNumber, Ref: earlier}
			if ok {
				reason.RecordID = id.String()
			}
			toFix(res, i, reason)
			continue
		}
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
// stock into d through the domain's one inbound rule ([receiving.Receive], lenient), answering the
// notes of every value it dropped or changed.
func (h ImportBatchesHandler) build(c chunkMeta, w batch.SaleWindow, r ImportBatchRow, maker func(makerRef) (SupplierFact, batch.MakerLink), d *batchDraft) ([]completeness.Note, error) {
	printed, notes := batchSpec(r)
	printed.OpeningStockPending = d.pendingStock // a fraction: the batch lands with no stock and the gap
	f, link := maker(makerRef{key: trimmed(r.ManufacturerKey), name: trimmed(r.ManufacturerName)})
	if link != batch.MakerLanded {
		// the supplier it names has not landed: the batch waits on its key (as a product does, import_products.go)
		printed.PendingMakerKey = trimmed(r.ManufacturerKey)
	}
	spec, dropped := printed.Normalise(batch.MakerFacts{Link: link, SupplierID: f.ID, Name: f.Name, MfgLicence: f.MfgLicence})
	notes = append(notes, dropped...)
	d.makerFills = spec.MakerFills
	m, op := c.author()
	ref := c.sourceReference()
	origin, err := bulkimport.NewOrigin(c.importID, r.Key)
	if err != nil {
		return nil, err
	}
	spec.BatchID, spec.MovementID, spec.ProductID, spec.TenantID, spec.Origin = h.newBatchID(), h.newMovementID().String(), d.productID, c.tenantID, origin
	spec.Actor, spec.Operator, spec.Reason, spec.SourceReference, spec.At = m, op, OpeningStockReason, &ref, h.d.now()
	b, opening, stockNotes, err := receiving.Receive(spec, d.stock, w, product.Lenient)
	if err != nil {
		return nil, err
	}
	d.b, d.opening = b, opening
	return append(append(notes, d.stockNotes...), stockNotes...), nil
}

// batchSpec reads a row's printed values into the import spec, noting each it cannot take: an
// expiry that is not YYYY-MM, a manufacture date that is not a date or is after the business day,
// an amount that is not rupees.
func batchSpec(r ImportBatchRow) (batch.ImportSpec, []completeness.Note) {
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
		if m, ok := bulkimport.ParseDate(v); ok {
			spec.ManufactureDate = m
		} else {
			notes = append(notes, note(batch.FieldManufactureDate, completeness.NoteInvalid, v))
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

// batchNumberKey is a batch number under its product, as the chunk compares its rows: by the product's
// source key, which a dry run may only assume.
type batchNumberKey struct{ product, number string }

// taken is the value a batch that lands takes (rule 4): its number under its product key.
func (k batchNumberKey) taken() string {
	return bulkimport.TakenValue(importFieldBatchNumber, k.product, k.number)
}
