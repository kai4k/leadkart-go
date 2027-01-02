package adapters

import (
	"encoding/json"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/drugschedule"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// ----- JSONB value-object serialisation -------------------------------------
//
// Nested aggregate VOs (line items, revisions, tax lines) persist as JSONB.
// Adapter-local DTOs with snake_case tags decouple the stored shape from the
// domain struct's Go field names (state-based persistence, ADR 0063).

type jsonLineBatch struct {
	BatchID          string `json:"batch_id"`
	BatchNumber      string `json:"batch_number"`
	ExpiryMonth      string `json:"expiry_month"`
	ManufacturerName string `json:"manufacturer_name"`
	ManufacturedOn   string `json:"manufactured_on,omitempty"`
	MRPPaise         int64  `json:"mrp_paise"`
	Quantity         int64  `json:"quantity"`
}

type jsonLineItem struct {
	ProductID       string                `json:"product_id"`
	SKU             string                `json:"sku"`
	Description     string                `json:"description"`
	Quantity        int32                 `json:"quantity"`
	UnitMrpPaise    int64                 `json:"unit_mrp_paise"`
	ListRatePaise   int64                 `json:"list_rate_paise"`
	DiscountBps     int32                 `json:"discount_bps"`
	UnitSalePaise   int64                 `json:"unit_sale_paise"`
	GstRateBps      int32                 `json:"gst_rate_bps"`
	HSN             string                `json:"hsn"`
	Schedule        drugschedule.Schedule `json:"schedule,omitempty"`
	RateOverridden  bool                  `json:"rate_overridden,omitempty"`
	SchemeID        string                `json:"scheme_id,omitempty"`
	FreeQuantity    int32                 `json:"free_quantity,omitempty"`
	SchemeValuation string                `json:"scheme_valuation,omitempty"`
	PriceSource     string                `json:"price_source,omitempty"`
	PTSRateMissing  bool                  `json:"pts_rate_missing,omitempty"`
	// Batches are on invoice lines only.
	Batches []jsonLineBatch `json:"batches,omitzero"`
}

// jsonTaxBasis is a revision's company state, place of supply and round-off rule (PUR-I26, GOR-I1).
type jsonTaxBasis struct {
	CompanyState  string `json:"company_state_code"`
	PlaceOfSupply string `json:"place_of_supply"`
	RoundOff      bool   `json:"round_off"`
}

type jsonRevision struct {
	Number              int64          `json:"number"`
	Items               []jsonLineItem `json:"items"`
	Note                string         `json:"note"`
	RevisedAt           time.Time      `json:"revised_at"`
	RevisedByMembership string         `json:"revised_by_membership"`
	TaxBasis            jsonTaxBasis   `json:"tax_basis"`
}

type jsonTaxLine struct {
	HSNCode           string `json:"hsn_code"`
	UQC               string `json:"uqc"`
	Quantity          int64  `json:"quantity"`
	GSTRateBps        int32  `json:"gst_rate_bps"`
	TaxableValuePaise int64  `json:"taxable_value_paise"`
	CGSTPaise         int64  `json:"cgst_paise"`
	SGSTPaise         int64  `json:"sgst_paise"`
	IGSTPaise         int64  `json:"igst_paise"`
	TaxAmountPaise    int64  `json:"tax_amount_paise"`
}

// jsonCreditLine is one credited line of a credit note (GOR-I6), stored in orders.credit_notes.lines.
type jsonCreditLine struct {
	Line              int          `json:"line"`
	ProductID         string       `json:"product_id"`
	Description       string       `json:"description,omitempty"`
	HSNCode           string       `json:"hsn_code"`
	GSTRateBps        int32        `json:"gst_rate_bps"`
	TaxableValuePaise int64        `json:"taxable_value_paise"`
	CGSTPaise         int64        `json:"cgst_paise"`
	SGSTPaise         int64        `json:"sgst_paise"`
	IGSTPaise         int64        `json:"igst_paise"`
	Returns           []jsonReturn `json:"returns,omitzero"`
	Units             int64        `json:"units,omitzero"`
	BilledUnits       int64        `json:"billed_units,omitzero"`
}

type jsonReturn struct {
	BatchID   string `json:"batch_id"`
	Qty       int64  `json:"qty"`
	Condition string `json:"condition"`
	Free      bool   `json:"free,omitzero"`
}

func marshalCreditLines(lines []creditnote.Line) ([]byte, error) {
	out := make([]jsonCreditLine, len(lines))
	for i, l := range lines {
		out[i] = jsonCreditLine{
			Line: l.Line, ProductID: l.ProductID, Description: l.Description, HSNCode: l.HSN, GSTRateBps: l.GSTRateBps, TaxableValuePaise: l.TaxablePaise,
			CGSTPaise: l.Tax.CGST, SGSTPaise: l.Tax.SGST, IGSTPaise: l.Tax.IGST, Units: l.Units, BilledUnits: l.BilledUnits,
		}
		for _, r := range l.Returns {
			out[i].Returns = append(out[i].Returns, jsonReturn{BatchID: r.BatchID, Qty: r.Qty, Condition: string(r.Condition), Free: r.Free})
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("orders repo: marshal credit lines: %w", err)
	}
	return b, nil
}

func unmarshalCreditLines(raw []byte) ([]creditnote.Line, error) {
	var in []jsonCreditLine
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("orders repo: unmarshal credit lines: %w", err)
	}
	out := make([]creditnote.Line, len(in))
	for i, j := range in {
		out[i] = creditnote.Line{
			Line: j.Line, ProductID: j.ProductID, Description: j.Description, HSN: j.HSNCode, GSTRateBps: j.GSTRateBps, TaxablePaise: j.TaxableValuePaise,
			Tax: quotation.Tax{CGST: j.CGSTPaise, SGST: j.SGSTPaise, IGST: j.IGSTPaise}, Units: j.Units, BilledUnits: j.BilledUnits,
		}
		for _, r := range j.Returns {
			out[i].Returns = append(out[i].Returns, creditnote.Return{BatchID: r.BatchID, Qty: r.Qty, Condition: creditnote.Condition(r.Condition), Free: r.Free})
		}
	}
	return out, nil
}

func lineItemToJSON(li quotation.LineItem) jsonLineItem {
	var batches []jsonLineBatch
	for _, b := range li.Batches {
		batches = append(batches, jsonLineBatch(b))
	}
	return jsonLineItem{
		Batches:   batches,
		ProductID: li.ProductID, SKU: li.SKU, Description: li.Description,
		Quantity: li.Quantity, UnitMrpPaise: li.UnitMrpPaise,
		ListRatePaise: li.ListRatePaise, DiscountBps: li.DiscountBps,
		UnitSalePaise: li.UnitSalePaise, GstRateBps: li.GstRateBps, HSN: li.HSN, Schedule: li.Schedule, RateOverridden: li.RateOverridden,
		SchemeID: li.SchemeID, FreeQuantity: li.FreeQuantity, SchemeValuation: li.SchemeValuation,
		PriceSource: li.PriceSource, PTSRateMissing: li.PTSRateMissing,
	}
}

func lineItemFromJSON(j jsonLineItem) quotation.LineItem {
	var batches []quotation.LineBatch
	for _, b := range j.Batches {
		batches = append(batches, quotation.LineBatch(b))
	}
	return quotation.LineItem{
		Batches:   batches,
		ProductID: j.ProductID, SKU: j.SKU, Description: j.Description,
		Quantity: j.Quantity, UnitMrpPaise: j.UnitMrpPaise,
		ListRatePaise: j.ListRatePaise, DiscountBps: j.DiscountBps,
		UnitSalePaise: j.UnitSalePaise, GstRateBps: j.GstRateBps, HSN: j.HSN, Schedule: j.Schedule, RateOverridden: j.RateOverridden,
		SchemeID: j.SchemeID, FreeQuantity: j.FreeQuantity, SchemeValuation: j.SchemeValuation,
		PriceSource: j.PriceSource, PTSRateMissing: j.PTSRateMissing,
	}
}

func marshalLineItems(items []quotation.LineItem) ([]byte, error) {
	out := make([]jsonLineItem, len(items))
	for i, li := range items {
		out[i] = lineItemToJSON(li)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("orders repo: marshal line items: %w", err)
	}
	return b, nil
}

func unmarshalLineItems(raw []byte) ([]quotation.LineItem, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var in []jsonLineItem
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("orders repo: unmarshal line items: %w", err)
	}
	out := make([]quotation.LineItem, len(in))
	for i, j := range in {
		out[i] = lineItemFromJSON(j)
	}
	return out, nil
}

func marshalRevisions(revs []quotation.Revision) ([]byte, error) {
	out := make([]jsonRevision, len(revs))
	for i, r := range revs {
		items := make([]jsonLineItem, len(r.Items))
		for j, li := range r.Items {
			items[j] = lineItemToJSON(li)
		}
		out[i] = jsonRevision{
			Number: r.Number, Items: items, Note: r.Note,
			RevisedAt: r.RevisedAt.UTC(), RevisedByMembership: r.RevisedByMembership.String(),
			TaxBasis: jsonTaxBasis{CompanyState: r.TaxBasis.CompanyState, PlaceOfSupply: r.TaxBasis.PlaceOfSupply, RoundOff: r.TaxBasis.RoundOff},
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("orders repo: marshal revisions: %w", err)
	}
	return b, nil
}

func unmarshalRevisions(raw []byte) ([]quotation.Revision, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var in []jsonRevision
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("orders repo: unmarshal revisions: %w", err)
	}
	out := make([]quotation.Revision, len(in))
	for i, jr := range in {
		items := make([]quotation.LineItem, len(jr.Items))
		for j, ji := range jr.Items {
			items[j] = lineItemFromJSON(ji)
		}
		out[i] = quotation.Revision{
			Number: jr.Number, Items: items, Note: jr.Note,
			RevisedAt: jr.RevisedAt.UTC(), RevisedByMembership: memberid.ID(jr.RevisedByMembership),
			TaxBasis: quotation.TaxBasis{CompanyState: jr.TaxBasis.CompanyState, PlaceOfSupply: jr.TaxBasis.PlaceOfSupply, RoundOff: jr.TaxBasis.RoundOff},
		}
	}
	return out, nil
}

func marshalTaxLines(lines []invoice.TaxLine) ([]byte, error) {
	out := make([]jsonTaxLine, len(lines))
	for i, tl := range lines {
		out[i] = jsonTaxLine{
			HSNCode: tl.HSNCode, UQC: tl.UQC, Quantity: tl.Quantity, GSTRateBps: tl.GSTRateBps, TaxableValuePaise: tl.TaxableValuePaise,
			CGSTPaise: tl.CGSTPaise, SGSTPaise: tl.SGSTPaise, IGSTPaise: tl.IGSTPaise, TaxAmountPaise: tl.TaxAmountPaise,
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("orders repo: marshal tax lines: %w", err)
	}
	return b, nil
}

func unmarshalTaxLines(raw []byte) ([]invoice.TaxLine, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var in []jsonTaxLine
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("orders repo: unmarshal tax lines: %w", err)
	}
	out := make([]invoice.TaxLine, len(in))
	for i, j := range in {
		out[i] = invoice.TaxLine{
			HSNCode: j.HSNCode, UQC: j.UQC, Quantity: j.Quantity, GSTRateBps: j.GSTRateBps, TaxableValuePaise: j.TaxableValuePaise,
			CGSTPaise: j.CGSTPaise, SGSTPaise: j.SGSTPaise, IGSTPaise: j.IGSTPaise, TaxAmountPaise: j.TaxAmountPaise,
		}
	}
	return out, nil
}

// ----- nullable-membership conversion ---------------------------------------

// pgUUIDFromMembershipPtr maps an optional membership pointer to a nullable
// pgtype.UUID. nil → NULL; a malformed id → NULL (impossible for validated
// aggregates).
func pgUUIDFromMembershipPtr(p *memberid.ID) pgtype.UUID {
	if p == nil {
		return pgconv.PgUUIDOrNull(uuid.Nil)
	}
	parsed, err := uuid.Parse(p.String())
	if err != nil {
		return pgconv.PgUUIDOrNull(uuid.Nil)
	}
	return pgconv.PgUUIDOrNull(parsed)
}

// membershipPtrFromPg maps a nullable pgtype.UUID back to an optional
// membership pointer. NULL → nil.
func membershipPtrFromPg(p pgtype.UUID) *memberid.ID {
	if !p.Valid {
		return nil
	}
	m := memberid.ID(uuid.UUID(p.Bytes).String())
	return &m
}

// uuidStringPtrOrNil maps an optional cross-module UUID string column to a
// nullable pgtype.UUID. "" → NULL.
func pgUUIDFromStringOrNull(s string) pgtype.UUID {
	parsed, err := uuid.Parse(s)
	if err != nil {
		return pgconv.PgUUIDOrNull(uuid.Nil)
	}
	return pgconv.PgUUIDOrNull(parsed)
}

// stringFromPgUUID returns the string form of a nullable uuid, "" when NULL.
func stringFromPgUUID(p pgtype.UUID) string {
	if !p.Valid {
		return ""
	}
	return uuid.UUID(p.Bytes).String()
}
