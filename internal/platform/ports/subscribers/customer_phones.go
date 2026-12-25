package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// HandlerRecordCustomerPhones is the stable cqrs name of the subscriber; the router keys dead letters by it.
const HandlerRecordCustomerPhones = "platform.subscribers.RecordCustomerPhones"

// arch-test:idempotency-via-upsert — the projection keys one row per CRM lead and an older fact changes nothing.

// RecordCustomerPhones keeps the phones of each company's customers, so the marketplace stops offering it their listings.
type RecordCustomerPhones struct {
	cmd command.RecordCustomerPhonesHandler
}

// NewRecordCustomerPhones wires the subscriber.
func NewRecordCustomerPhones(cmd command.RecordCustomerPhonesHandler) *RecordCustomerPhones {
	return &RecordCustomerPhones{cmd: cmd}
}

// Handle is the typed cqrs handler for `crm.customer_phones_set.v1`.
func (h *RecordCustomerPhones) Handle(ctx context.Context, evt *crmevents.CustomerPhonesSetV1) error {
	customers := make([]command.CustomerPhone, len(evt.Items))
	for i, it := range evt.Items {
		customers[i] = command.CustomerPhone{CrmLeadID: it.LeadID.String(), PhoneE164: it.PhoneE164}
	}
	if err := h.cmd.Handle(ctx, command.RecordCustomerPhonesCommand{TenantID: platformlead.TenantID(evt.TenantIDClaim.String()), Customers: customers, At: evt.OccurredAtUTC}); err != nil {
		return fmt.Errorf("platform subscribers: record customer phones: %w", err)
	}
	return nil
}

// CustomerPhoneHandlers returns the customer-phone cqrs handler.
func CustomerPhoneHandlers(h *RecordCustomerPhones) []cqrs.EventHandler {
	// idempotent (an upsert), so a dead letter may be replayed at any time
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerRecordCustomerPhones, h.Handle))}
}
