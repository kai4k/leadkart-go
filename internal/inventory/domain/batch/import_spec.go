package batch

import (
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// MakerLink is how a row's manufacturer resolved.
type MakerLink int

const (
	// MakerUnknown means no supplier; the maker stays the text the row printed.
	MakerUnknown MakerLink = iota
	// MakerLanded means a supplier of the company, by a landed key or by its exact name.
	MakerLanded
	// MakerAssumed means, on a dry run, a key the importer assumes an earlier chunk lands; the supplier is
	// not known yet.
	MakerAssumed
)

// MakerFacts is what the import knows of the supplier a row's manufacturer resolved to.
type MakerFacts struct {
	Link MakerLink
	// SupplierID, Name and MfgLicence are the supplier's own (a landed link only; "" when it has no licence).
	SupplierID, Name, MfgLicence string
}

// ReceiptSpec is what one batch and its inbound movement are built from, by hand (a batch added with
// opening stock, a goods receipt) or by import: the identities, the author, the printed facts, the
// movement's words and the instant. [receiving.Receive] builds the batch and the ledger row from it.
type ReceiptSpec struct {
	BatchID ID
	// MovementID is the id of the inbound ledger row (a stockmovement.ID).
	MovementID string
	ProductID  product.ID
	TenantID   tenant.ID
	// Actor and Operator are the author: exactly one is set (a member, or LeadKart staff importing
	// inside operator scope). A batch added by hand has an actor.
	Actor    membership.ID
	Operator uuid.UUID
	// Origin is the import and source key an imported batch carries (lenient receipts only).
	Origin bulkimport.Origin
	// Printed are the facts as printed on the carton; money nil and a zero time are none.
	Printed ImportSpec
	// MakerFills are the maker fields a supplier an import dry run assumes lands fills on commit, so
	// the dry run does not call them gaps.
	MakerFills []string
	// Reason and SourceReference are the ledger row's words.
	Reason          string
	SourceReference *string
	At              time.Time
}

// PrintedOf is the printed facts of a batch added by hand: every amount is given.
func PrintedOf(s Spec) ImportSpec {
	mrp, purchase := s.MRPPaise, s.PurchasePricePaise
	return ImportSpec{
		BatchNumber: s.BatchNumber, ExpiryDate: s.ExpiryDate, ManufactureDate: s.ManufactureDate,
		ManufacturerName: s.ManufacturerName, ManufacturingLicenceNumber: s.ManufacturingLicenceNumber,
		MRPPaise: &mrp, PurchasePricePaise: &purchase,
	}
}

// Normalise links the row's maker and drops what the domain's own rules refuse, noting each value it
// dropped: the import's one judgement of a printed batch (the create path refuses instead, in
// [receiving.Receive] strict). A supplier of the company is the batch's supplier; an empty printed name
// takes its name, and an empty licence takes its manufacturing licence only beside its own name (the
// printed one empty or the same, case ignored): a licence never lands beside another maker's name. On a
// dry run, a supplier the importer assumes lands fills on commit what it would fill now, as far as can
// be known: with no printed name, the name and the licence.
func (s ImportSpec) Normalise(makers MakerFacts) (ReceiptSpec, []completeness.Note) {
	var fills []string
	switch makers.Link {
	case MakerLanded:
		s.SupplierID = makers.SupplierID
		sameMaker := s.ManufacturerName == "" || strings.EqualFold(s.ManufacturerName, makers.Name)
		if s.ManufacturerName == "" {
			s.ManufacturerName = makers.Name
		}
		if sameMaker && s.ManufacturingLicenceNumber == "" {
			s.ManufacturingLicenceNumber = makers.MfgLicence
		}
	case MakerAssumed:
		if s.ManufacturerName == "" {
			fills = []string{FieldManufacturerName, FieldManufacturingLicenceNumber}
		}
	}
	printed, notes := NormaliseImport(s)
	return ReceiptSpec{Printed: printed, MakerFills: fills}, notes
}
