package supplier

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no supplier for the (tenant, id) pair (404).
var ErrNotFound = errors.New("supplier: not found")

// ErrGSTINTaken — the company already has a live supplier with this GSTIN (409).
var ErrGSTINTaken = errors.New("supplier: a live supplier already has this GSTIN")

// ErrSourceKeyTaken — another supplier of the company already carries the source key an import row came
// under (a second commit of the key raced this one; the import answers it as its 409 conflict).
var ErrSourceKeyTaken = errors.New("supplier: a supplier already carries this source key")

// Repository persists [Supplier] aggregates.
type Repository interface {
	// Add persists a new supplier and drains its events. [ErrGSTINTaken] on the live-GSTIN unique index.
	Add(ctx context.Context, s *Supplier) error

	// AddMany persists the suppliers of one workbook import chunk (all of tenantID, from [NewImported]):
	// in ONE multi-row statement, draining their Registered events as one batched integration event, joining
	// the ambient transaction (the chunk's) when ctx carries one. [ErrGSTINTaken] when one would be a second
	// live supplier of its GSTIN, [ErrSourceKeyTaken] when a key is already on a supplier.
	AddMany(ctx context.Context, tenantID tenant.ID, ss []*Supplier) error

	// ListIDsBySourceKeys answers, among keys, the suppliers of tenantID that carry one as the key an import
	// landed them under (design 2026-12-12 §4.2.1: the record is its own claim), each with its id.
	ListIDsBySourceKeys(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]Keyed, error)

	// ListLiveGSTINs answers, among gstins, those a live (active) supplier of tenantID holds, each with
	// that supplier's id.
	ListLiveGSTINs(ctx context.Context, tenantID tenant.ID, gstins []string) (map[string]ID, error)

	// ListPaymentTermsByIDs answers the payment terms of the suppliers of tenantID among ids (an id of no
	// supplier of the company is absent): what an import works a missing due date out from.
	ListPaymentTermsByIDs(ctx context.Context, tenantID tenant.ID, ids []ID) (map[ID]PaymentTerms, error)

	// GetByID returns the supplier or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Supplier, error)

	// UpdateByID row-locks the supplier, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Supplier) (bool, error)) error
}

// PaymentTerms are what a supplier's bills fall due by: its terms in days and its MSME category, which
// caps them for a micro or small supplier ([MSMECategory.DueDateCapped]).
type PaymentTerms struct {
	Days int
	MSME MSMECategory
}

// Keyed is a record named by its source key: its id and the import that landed it (what ADR 0081 rule 2
// tells a repeat inside one workbook from a key an earlier import landed by).
type Keyed struct {
	ID       ID
	ImportID uuid.UUID
}
