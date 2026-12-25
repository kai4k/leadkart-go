package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// CustomerPhone is one customer a company's CRM holds: the CRM lead and its phone.
type CustomerPhone struct {
	CrmLeadID string
	PhoneE164 string
}

// CustomerPhoneRecorder is Platform's projection of each company's customers' phones (PBI-19).
type CustomerPhoneRecorder interface {
	// Record keeps the latest phone of each customer: a fact older than the one held changes nothing, so a replay is safe.
	Record(ctx context.Context, tenant platformlead.TenantID, customers []CustomerPhone, at time.Time) error
}

// RecordCustomerPhonesCommand is the CRM's report of its customers' phones.
type RecordCustomerPhonesCommand struct {
	TenantID  platformlead.TenantID
	Customers []CustomerPhone
	At        time.Time
}

// RecordCustomerPhonesHandler folds the report into the projection.
type RecordCustomerPhonesHandler struct{ phones CustomerPhoneRecorder }

// NewRecordCustomerPhonesHandler wires the handler.
func NewRecordCustomerPhonesHandler(phones CustomerPhoneRecorder) RecordCustomerPhonesHandler {
	if phones == nil {
		panic("command: NewRecordCustomerPhonesHandler phones required")
	}
	return RecordCustomerPhonesHandler{phones: phones}
}

// Handle records the report.
func (h RecordCustomerPhonesHandler) Handle(ctx context.Context, cmd RecordCustomerPhonesCommand) error {
	if err := h.phones.Record(ctx, cmd.TenantID, cmd.Customers, cmd.At); err != nil {
		return fmt.Errorf("record customer phones: %w", err)
	}
	return nil
}
