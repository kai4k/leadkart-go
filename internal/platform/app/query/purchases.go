package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// PurchaseLead is the lead of a purchase as its buyer may see it: the name masked, the place and the tier. It is absent
// once the buyer can no longer see the lead (a failed purchase released it).
type PurchaseLead struct {
	MaskedName string
	City       string
	District   string
	State      string
	Tier       string
}

// PurchaseView is one purchase as its buyer reads it. Stalled is derived on every read, never stored (ADR 0086 §5): a
// purchase that is still pending [messaging.SagaStallAfter] after it was requested.
type PurchaseView struct {
	Version           int64
	ID                string
	LeadID            string
	TenantID          string
	MembershipID      string
	State             string
	PricingMode       string
	ListPricePaisa    int64
	AmountPaisa       *int64
	FailureCode       string
	PurchasedAt       time.Time
	ConfirmedAt       *time.Time
	FailedAt          *time.Time
	CrmLeadID         string
	CrmLinkedExisting bool
	Lead              *PurchaseLead
	Stalled           bool
}

// PurchaseRecord is what the reader holds of a purchase: the purchase itself, the CRM link (filled once the CRM reports
// the lead landed) and the lead's facts when the buyer may still see the lead.
type PurchaseRecord struct {
	Purchase          platformlead.PurchaseSnapshot
	CrmLeadID         string
	CrmLinkedExisting bool
	Lead              *LeadFacts
}

// LeadFacts are the lead's public columns a purchase shows: the name already masked (it is stored masked, the real name is never read).
type LeadFacts struct {
	MaskedName string
	City       string
	District   string
	State      string
	Tier       string
}

// PurchaseReader reads a company's purchase under its own scope (row level security shows no other company's).
type PurchaseReader interface {
	// GetPurchase returns the purchase or [platformlead.ErrPurchaseNotFound].
	GetPurchase(ctx context.Context, tenant platformlead.TenantID, id platformlead.PurchaseID) (PurchaseRecord, error)
}

// GetPurchaseQuery names the purchase and the company reading it. OnlyMember, when set, limits the read to the
// purchases that member requested (a purchaser without the read-all permission reads their own only).
type GetPurchaseQuery struct {
	TenantID   platformlead.TenantID
	PurchaseID platformlead.PurchaseID
	OnlyMember *unverifiedcontact.MembershipID
}

// GetPurchaseHandler answers one purchase; one that is not the reader's own is not found.
type GetPurchaseHandler struct {
	reader PurchaseReader
	now    func() time.Time
}

// NewGetPurchaseHandler wires the handler.
func NewGetPurchaseHandler(reader PurchaseReader, now func() time.Time) GetPurchaseHandler {
	if now == nil {
		panic("query: NewGetPurchaseHandler now required")
	}
	return GetPurchaseHandler{reader: reader, now: now}
}

// Handle reads the purchase.
func (h GetPurchaseHandler) Handle(ctx context.Context, q GetPurchaseQuery) (PurchaseView, error) {
	rec, err := h.reader.GetPurchase(ctx, q.TenantID, q.PurchaseID)
	if err != nil {
		if errors.Is(err, platformlead.ErrPurchaseNotFound) {
			return PurchaseView{}, err
		}
		return PurchaseView{}, fmt.Errorf("get purchase: %w", err)
	}
	if q.OnlyMember != nil && rec.Purchase.MembershipID != *q.OnlyMember {
		return PurchaseView{}, platformlead.ErrPurchaseNotFound
	}
	return purchaseViewOf(rec, h.now()), nil
}

// purchaseViewOf is the one mapping of what the reader holds to what the buyer reads; the stall is derived at now.
func purchaseViewOf(rec PurchaseRecord, now time.Time) PurchaseView {
	s := rec.Purchase
	v := PurchaseView{
		ID: s.ID.String(), LeadID: s.LeadID.String(), Version: s.Version, TenantID: s.TenantID.String(), MembershipID: s.MembershipID.String(),
		State: string(s.State), PricingMode: s.PricingMode, ListPricePaisa: s.ListPricePaisa,
		AmountPaisa: s.AmountPaisa, FailureCode: s.FailureCode, PurchasedAt: s.PurchasedAt, ConfirmedAt: s.ConfirmedAt, FailedAt: s.FailedAt,
		CrmLeadID: rec.CrmLeadID, CrmLinkedExisting: rec.CrmLinkedExisting,
		Stalled: messaging.SagaStalled(s.State == platformlead.PurchasePending, s.RequestedAt, now),
	}
	if f := rec.Lead; f != nil {
		v.Lead = &PurchaseLead{MaskedName: f.MaskedName, City: f.City, District: f.District, State: f.State, Tier: f.Tier}
	}
	return v
}
