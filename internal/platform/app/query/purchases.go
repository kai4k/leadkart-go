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

// PurchaseView is one purchase as its buyer reads it. Stalled is derived on every read, never stored (ADR 0086 §5): a
// purchase that is still pending [messaging.SagaStallAfter] after it was requested.
type PurchaseView struct {
	ID             string
	PlatformLeadID string
	TenantID       string
	MembershipID   string
	AssignTo       string
	ConfirmInCrm   bool
	State          string
	PricingMode    string
	ListPricePaisa int64
	AmountPaisa    *int64
	FailureCode    string
	PurchasedAt    time.Time
	ConfirmedAt    *time.Time
	FailedAt       *time.Time
	Stalled        bool
}

// PurchaseReader reads a company's purchase under its own scope (row level security shows no other company's).
type PurchaseReader interface {
	// GetPurchase returns the purchase or [platformlead.ErrPurchaseNotFound].
	GetPurchase(ctx context.Context, tenant platformlead.TenantID, id platformlead.PurchaseID) (platformlead.PurchaseSnapshot, error)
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
	s, err := h.reader.GetPurchase(ctx, q.TenantID, q.PurchaseID)
	if err != nil {
		if errors.Is(err, platformlead.ErrPurchaseNotFound) {
			return PurchaseView{}, err
		}
		return PurchaseView{}, fmt.Errorf("get purchase: %w", err)
	}
	if q.OnlyMember != nil && s.MembershipID != *q.OnlyMember {
		return PurchaseView{}, platformlead.ErrPurchaseNotFound
	}
	v := PurchaseView{
		ID: s.ID.String(), PlatformLeadID: s.LeadID.String(), TenantID: s.TenantID.String(), MembershipID: s.MembershipID.String(),
		ConfirmInCrm: s.ConfirmInCrm, State: string(s.State), PricingMode: s.PricingMode, ListPricePaisa: s.ListPricePaisa,
		AmountPaisa: s.AmountPaisa, FailureCode: s.FailureCode, PurchasedAt: s.PurchasedAt, ConfirmedAt: s.ConfirmedAt, FailedAt: s.FailedAt,
		Stalled: messaging.SagaStalled(s.State == platformlead.PurchasePending, s.PurchasedAt, h.now()),
	}
	if s.AssignTo != nil {
		v.AssignTo = s.AssignTo.String()
	}
	return v, nil
}
