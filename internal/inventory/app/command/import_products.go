package command

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// ImportProductRow is one row of a products import chunk (workbook v1, the Products sheet), as the
// browser sends it: every value is the cell's text.
type ImportProductRow struct {
	Key             string `json:"source_key"`
	Name            string `json:"name"`
	SKU             string `json:"sku,omitzero"`
	PackSize        string `json:"pack_size,omitzero"`
	DosageForm      string `json:"dosage_form,omitzero"`
	HSNCode         string `json:"hsn_code,omitzero"`
	GSTPercent      string `json:"gst_percent,omitzero"`
	OwnBrand        string `json:"own_brand,omitzero"`
	Status          string `json:"status,omitzero"`
	Category        string `json:"category,omitzero"`
	Composition     string `json:"composition,omitzero"`
	DrugSchedule    string `json:"drug_schedule,omitzero"`
	DefaultSaleRate string `json:"default_sale_rate,omitzero"`
	Manufacturer    string `json:"manufacturer,omitzero"`
	ManufacturerKey string `json:"manufacturer_key,omitzero"`
}

// SourceKey is the row's source key ([bulkimport.Keyed]).
func (r ImportProductRow) SourceKey() string { return r.Key }

// Label is the row's name ([bulkimport.Keyed]).
func (r ImportProductRow) Label() string { return r.Name }

// ImportProductsCommand is one chunk of a products import into TenantID by Actor (a member of the
// company, or LeadKart staff inside the operator scope). CommandID is the request's X-Command-Id
// (a commit requires one). Retry marks a retry of held rows from the Import inbox: the request's rows
// are those rows, in order, and nothing is held again. ChunkID fixes the chunk's id (the cascade's
// deterministic one); zero is a fresh id.
type ImportProductsCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportProductRow]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	ChunkID   uuid.UUID
}

// The product row fields the import judges, as the answer names them.
const (
	importFieldSKU             = "sku"
	importFieldName            = "name"
	importFieldOwnBrand        = "own_brand"
	importFieldStatus          = "status"
	importFieldDefaultSaleRate = "default_sale_rate"
)

// ImportProductsHandler lands one chunk of products row by row (ADR 0081): a row with a SKU, a
// name and a source key of its own is created, incomplete when a catalogue field is missing
// (dropped values are noted); a row to fix is held in the Import inbox; a key landed before is
// already there. A dry run answers the same and writes nothing.
type ImportProductsHandler struct {
	d            importDeps
	products     product.Repository
	policy       PolicyReader
	newProductID func() product.ID
}

// NewImportProductsHandler wires the handler; every dependency is required (a nil one
// panics).
func NewImportProductsHandler(uow pg.UnitOfWork, products product.Repository, policy PolicyReader, suppliers SupplierFactsReader,
	held HeldRowReader, events OutboxEnqueuer,
	now func() time.Time, newProductID func() product.ID, newChunkID func() uuid.UUID,
) ImportProductsHandler {
	if now == nil {
		panic("command: NewImportProductsHandler now required")
	}
	d := importDeps{uow: uow, suppliers: suppliers, held: held, events: events, now: now, newChunkID: newChunkID}
	d.check("NewImportProductsHandler")
	if products == nil || policy == nil || newProductID == nil {
		panic("command: NewImportProductsHandler all dependencies required")
	}
	return ImportProductsHandler{d: d, products: products, policy: policy, newProductID: newProductID}
}

// Handle lands the chunk and answers every row's state, in row order (with the record ids on a
// commit). Errors: completeness.ErrAuthor, bulkimport.ErrCommandIDRequired,
// bulkimport.ErrConflict (the company changed under the commit), and a product the domain refuses
// once its values are normalised (a defect, never the row's fault); nothing is written then.
func (h ImportProductsHandler) Handle(ctx context.Context, cmd ImportProductsCommand) (bulkimport.LandingResult, error) {
	req := cmd.Request
	if err := checkRetryRows(cmd.Retry, len(req.Rows)); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import products: %w", err)
	}
	c := metaOf(cmd.TenantID, cmd.Actor, req, cmd.CommandID, cmd.Retry, cmd.ChunkID)
	return runChunk(ctx, h.d, "import products", c, req.Rows,
		func(ctx context.Context) ([]bulkimport.Landed, []productDraft, error) { return h.judge(ctx, c, req) },
		func(ctx context.Context, res []bulkimport.Landed, drafts []productDraft, holds []bulkimport.Held) error {
			return h.write(ctx, c, res, drafts, holds)
		},
		product.ErrSKUTaken, product.ErrSKUTakenByInactive, product.ErrSourceKeyTaken)
}

// productDraft is a row being judged: its SKU, the product it builds once it is built, and the
// earlier row of the chunk whose SKU it repeats (-1 for none).
type productDraft struct {
	sku         string
	p           *product.Product
	clashesWith int
}

func (d productDraft) clashIndex() int { return d.clashesWith }
func (d productDraft) built() bool     { return d.p != nil }

// known is what earlier imports landed under keys: the products that carry them (rule 3).
func (h ImportProductsHandler) known(ctx context.Context, tid tenant.ID, keys []string) (map[string]bulkimport.Known, error) {
	got, err := h.products.ListIDsBySourceKeys(ctx, tid, keys)
	if err != nil {
		return nil, fmt.Errorf("read the landed products keys: %w", err)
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
func (h ImportProductsHandler) Retry(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
	return retryHeld(ctx, h.d.held, tenant.ID(tid), bulkimport.KindProducts, retry,
		func(ctx context.Context, req bulkimport.LandingRequest[ImportProductRow], retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, ImportProductsCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID, Retry: retry, ChunkID: chunkID})
		})
}

// RetryReleased lands the rows a release names as one retry chunk under cmd.ChunkID, reading each again
// from the inbox ([retryReleased]).
func (h ImportProductsHandler) RetryReleased(ctx context.Context, cmd RetryReleasedCommand) (RetryReleasedResult, error) {
	return retryReleased(ctx, h.d.held, bulkimport.KindProducts, cmd,
		func(ctx context.Context, req bulkimport.LandingRequest[ImportProductRow], retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, ImportProductsCommand{TenantID: cmd.TenantID, Actor: cmd.Actor, Request: req, Retry: retry, ChunkID: chunkID})
		})
}

// judge decides every row: the shared triage, then the product rules.
func (h ImportProductsHandler) judge(ctx context.Context, c chunkMeta, req bulkimport.LandingRequest[ImportProductRow]) ([]bulkimport.Landed, []productDraft, error) {
	keys := make([]string, len(req.Rows))
	for i, r := range req.Rows {
		keys[i] = r.Key
	}
	known, err := h.known(ctx, c.tenantID, keys)
	if err != nil {
		return nil, nil, err
	}
	var assumed []string
	if c.dryRun {
		assumed = req.AssumeKeys[bulkimport.KindProducts]
	}
	res := bulkimport.Triage(bulkimport.KindProducts, bulkimport.TriageImport(req.ImportID, c.retry), req.Rows, known, assumed)
	drafts := make([]productDraft, len(req.Rows))
	var refs []makerRef
	for i, r := range req.Rows {
		drafts[i].clashesWith = -1
		if res[i].State != "" {
			continue
		}
		sku := strings.ToUpper(trimmed(r.SKU))
		if sku == "" {
			sku = strings.ToUpper(trimmed(r.Key))
		}
		if reason, bad := bulkimport.TextReason(importFieldSKU, sku, product.SKUMaxLength); bad {
			toFix(res, i, reason)
			continue
		}
		if reason, bad := bulkimport.TextReason(importFieldName, trimmed(r.Name), product.NameMaxLength); bad {
			toFix(res, i, reason)
			continue
		}
		drafts[i].sku = sku
		refs = append(refs, makerRef{key: trimmed(r.ManufacturerKey), name: trimmed(r.Manufacturer)})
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
	// a product's contract manufacturer is text only: an assumed supplier changes nothing on it
	maker, err := h.d.makers(ctx, c.tenantID, refs, nil)
	if err != nil {
		return nil, nil, err
	}
	m, op := c.author()
	now := h.d.now()
	// policy-reads: drug_schedule.mode
	required := versioned.Policy.DrugSchedule.Mode == commercepolicy.DrugScheduleRequired
	for i, r := range req.Rows {
		if res[i].State != "" {
			continue
		}
		spec, notes := productSpec(versioned.Policy, r, drafts[i].sku)
		if f, link := maker(makerRef{key: trimmed(r.ManufacturerKey), name: trimmed(r.Manufacturer)}); link == batch.MakerLanded {
			spec.Manufacturer = f.Name
		} else {
			// the supplier it names has not landed (its row is held, or it is not in the workbook yet): the
			// product waits on its key, and the relink subscriber links it when that supplier lands
			spec.PendingMakerKey = trimmed(r.ManufacturerKey)
		}
		spec, dropped := product.NormaliseImport(spec)
		origin, err := bulkimport.NewOrigin(c.importID, r.Key)
		if err != nil {
			return nil, nil, fmt.Errorf("row %d: %w", i, err)
		}
		p, err := product.NewImported(h.newProductID(), c.tenantID, m, op, origin, spec, now)
		if err != nil {
			return nil, nil, fmt.Errorf("row %d: %w", i, err)
		}
		drafts[i].p = p
		gaps := p.MissingFields(required)
		notes = append(notes, dropped...)
		res[i].State, res[i].ID, res[i].MissingFields, res[i].Notes = landedState(gaps), p.ID().String(), gaps, notes
		res[i].Takes = []string{bulkimport.TakenValue(importFieldSKU, drafts[i].sku)}
	}
	return res, drafts, nil
}

// clashes marks to fix every row whose SKU another product holds (any product of the company,
// active or not: a SKU never frees up) or an earlier row of the chunk takes; a SKU an earlier chunk of the
// import took (taken) names that chunk's row too (beside the product on a commit).
func (h ImportProductsHandler) clashes(ctx context.Context, tid tenant.ID, taken bulkimport.Taken, rows []ImportProductRow, res []bulkimport.Landed, drafts []productDraft) error {
	var skus []string
	for i := range rows {
		if res[i].State == "" {
			skus = append(skus, drafts[i].sku)
		}
	}
	if len(skus) == 0 {
		return nil
	}
	held, err := h.products.ListIDsBySKU(ctx, tid, skus)
	if err != nil {
		return fmt.Errorf("read the held SKUs: %w", err)
	}
	first := map[string]int{}
	for i := range rows {
		if res[i].State != "" {
			continue
		}
		sku := drafts[i].sku
		id, ok := held[sku]
		if earlier := taken.First(bulkimport.KindProducts, bulkimport.TakenValue(importFieldSKU, sku), id.String()); ok || earlier != nil {
			reason := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: importFieldSKU, Ref: earlier}
			if ok {
				reason.RecordID = id.String()
			}
			toFix(res, i, reason)
			continue
		}
		if j, ok := first[sku]; ok {
			toFix(res, i, bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: importFieldSKU,
				Ref: &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: rows[j].Key}})
			drafts[i].clashesWith = j
			continue
		}
		first[sku] = i
	}
	return nil
}

// productSpec reads a row's values into the import spec, noting each value it cannot take: a GST %
// that is not a number or not an active rate of the company and a drug schedule not in its list (the
// one catalogue rule, [product.ResolveCatalogue] lenient), a yes/no, status or rate that does not read.
func productSpec(p commercepolicy.Policy, r ImportProductRow, sku string) (product.ImportSpec, []completeness.Note) {
	var notes []completeness.Note
	spec := product.ImportSpec{
		SKU: sku, Name: trimmed(r.Name), DosageForm: r.DosageForm, PackSize: r.PackSize, HSNCode: r.HSNCode,
		ProductCategory: r.Category, Manufacturer: r.Manufacturer, Composition: r.Composition, Active: true,
	}
	choice := product.CatalogueChoice{Create: true}
	if v := trimmed(r.GSTPercent); v != "" {
		bps, ok := bulkimport.ParseRupees(v) // a percent to two places is basis points, as rupees are paise
		if !ok || bps < 0 {
			notes = append(notes, note(product.FieldGSTRate, completeness.NoteInvalid, v))
		} else {
			percent := int(bps)
			choice.GSTPercent, choice.GSTText = &percent, v
		}
	}
	if v := trimmed(r.DrugSchedule); v != "" {
		choice.Schedule, choice.ScheduleGiven, choice.ScheduleByLabel = v, true, true
	}
	cat, catNotes, _ := product.ResolveCatalogue(p, choice, product.Lenient)
	notes = append(notes, catNotes...)
	spec.GSTRateID, spec.GSTRateBps, spec.DrugScheduleClassID = cat.GSTRateID, cat.GSTRateBps, cat.ScheduleClassID
	v := trimmed(r.OwnBrand)
	if own, ok := bulkimport.ParseYesNo(v); ok {
		spec.OwnBrand = own
	} else {
		notes = append(notes, note(importFieldOwnBrand, completeness.NoteInvalid, v))
	}
	switch v := trimmed(r.Status); {
	case v == "" || strings.EqualFold(v, "active"):
	case strings.EqualFold(v, "inactive"):
		spec.Active = false
	default:
		notes = append(notes, note(importFieldStatus, completeness.NoteInvalid, v))
	}
	if v := trimmed(r.DefaultSaleRate); v != "" {
		paise, ok := bulkimport.ParseRupees(v)
		if !ok || paise < 0 || paise > product.DefaultSaleRateMaxPaise {
			notes = append(notes, note(importFieldDefaultSaleRate, completeness.NoteInvalid, v))
		} else {
			spec.DefaultSaleRatePaise = paise
		}
	}
	return spec, notes
}

// write adds the chunk's new products in one statement, then lands the chunk.
func (h ImportProductsHandler) write(ctx context.Context, c chunkMeta, res []bulkimport.Landed, drafts []productDraft, holds []bulkimport.Held) error {
	var ps []*product.Product
	for _, d := range drafts {
		if d.p != nil {
			ps = append(ps, d.p)
		}
	}
	if len(ps) > 0 {
		if err := h.products.AddMany(ctx, c.tenantID, ps); err != nil {
			return fmt.Errorf("add the products: %w", err)
		}
	}
	return land(ctx, h.d, bulkimport.KindProducts, c, res, holds, func(f bulkimport.ChunkFacts, tid uuid.UUID, ids []uuid.UUID) integrationevents.Event {
		return integrationevents.ProductsImportedV1{ChunkFacts: f, TenantIDClaim: tid, ProductIDs: ids}
	})
}
