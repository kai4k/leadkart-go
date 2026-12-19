package crmlead

import (
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// PurchaseLink is a bought lead the company already held, attached to the lead that holds its number
// (design 2.9): the purchase is found through the link, never as a second lead.
type PurchaseLink struct {
	PurchaseID     string
	PlatformLeadID string
	At             time.Time
}

// PurchaseAttachedEvent fires when [CrmLead.AttachPurchase] links a bought lead to this one.
type PurchaseAttachedEvent struct {
	LeadID         ID
	TenantID       tenant.ID
	PurchaseID     string
	PlatformLeadID string
	At             time.Time
}

func (PurchaseAttachedEvent) isCrmLeadEvent() {}

// AttachPurchase links a bought lead to this lead, which already holds the number. The lead keeps its
// owner and its profile: only the link and the fact are new. The caller answers a replay before this
// (the purchase is looked up first), so a second attach of one purchase is the table's refusal.
func (l *CrmLead) AttachPurchase(purchaseID, platformLeadID string, at time.Time) error {
	if err := validateUUIDString("purchase id", strings.TrimSpace(purchaseID)); err != nil {
		return err
	}
	if err := validateUUIDString("platform lead id", strings.TrimSpace(platformLeadID)); err != nil {
		return err
	}
	if at.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	l.purchaseLinks = append(l.purchaseLinks, PurchaseLink{PurchaseID: purchaseID, PlatformLeadID: platformLeadID, At: at})
	l.record(PurchaseAttachedEvent{LeadID: l.id, TenantID: l.tenantID, PurchaseID: purchaseID, PlatformLeadID: platformLeadID, At: at})
	return nil
}

// PullPurchaseLinks drains the links recorded since the lead was loaded; the repository writes them
// with the lead's state.
func (l *CrmLead) PullPurchaseLinks() []PurchaseLink {
	out := l.purchaseLinks
	l.purchaseLinks = nil
	return out
}
