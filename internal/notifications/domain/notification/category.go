package notification

import (
	"fmt"
	"slices"
)

// Category tags the source-domain of a notification — used by the
// dedup-key partial unique index + by the inbox UI for icon/colour
// selection.
type Category string

// Closed catalogue. Wire-stable lowercase strings — match the CHECK
// constraint on notifications.notifications.category in the init
// migration. Adding a new category lands in a migration + extends
// this enum simultaneously.
const (
	// CategoryLeadAssigned — a CRM lead landed in the recipient's
	// caseload (CrmLeadAssignedV1 subscriber).
	CategoryLeadAssigned Category = "lead_assigned"

	// CategoryLeadConverted — a CRM lead transitioned to converted
	// (CrmLeadConvertedV1 subscriber). Routed to the lead owner +
	// management chain.
	CategoryLeadConverted Category = "lead_converted"

	// CategoryOrderConfirmed — an order moved to confirmed
	// (OrderConfirmedV1 subscriber). Routed to the order creator.
	CategoryOrderConfirmed Category = "order_confirmed"

	// CategoryOrderDelivered — an order moved to delivered
	// (OrderAdvancedV1 with NewState=delivered subscriber).
	CategoryOrderDelivered Category = "order_delivered"

	// CategoryWorkItemAssigned — a Task was assigned to the recipient.
	CategoryWorkItemAssigned Category = "work_item_assigned"

	// CategoryWorkItemOverdue — a Task assigned to the recipient went
	// overdue, OR a subordinate's task went overdue (the management-
	// chain fan-out routes BOTH to the same category; the message
	// content distinguishes).
	CategoryWorkItemOverdue Category = "work_item_overdue"

	// CategoryStockExpiring — a Batch is within its expiry alert
	// window (BatchExpiringSoonV1 subscriber).
	CategoryStockExpiring Category = "stock_expiring"

	// CategoryStockBelowReorder — a Product is below its reorder level
	// (ProductBelowReorderLevelV1 subscriber).
	CategoryStockBelowReorder Category = "stock_below_reorder"

	// CategoryReminder — CRM reminder due (per BRD §4.6).
	CategoryReminder Category = "reminder"

	// CategoryMemberHandover — a leaver's work was handed on (ADR 0077): the digests the admin, the
	// team lead, the moved reports and the new approver get once the handover finishes.
	CategoryMemberHandover Category = "member_handover"

	// CategoryTargetSet — the recipient's sales target for a month was set or changed
	// (TargetPlanSetV1 subscriber).
	CategoryTargetSet Category = "target_set"

	// CategoryApprovalRequested — a request waits for the recipient's decision:
	// a discount or write-off request, to the nearest member above the requester
	// whose limit covers it (ApprovalRequestedV1 subscriber; approvals design
	// 2026-11-29), or a sign-in email-change request, to everyone who may decide
	// it (EmailChangeRequestedV1 subscriber; ADR 0078).
	CategoryApprovalRequested Category = "approval_requested"

	// CategoryApprovalDecided — the recipient's own discount or write-off
	// request was approved, rejected or superseded (ApprovalDecidedV1
	// subscriber).
	CategoryApprovalDecided Category = "approval_decided"

	// CategoryInvoiceDueSoon — an open invoice is due soon or due today
	// (InvoiceDueSoonV1 subscriber). Routed to accounts and the customer's lead owner.
	CategoryInvoiceDueSoon Category = "invoice_due_soon"

	// CategoryInvoiceOverdue — an open invoice is past its due date
	// (InvoiceOverdueV1 subscriber; repeats weekly). Routed like invoice_due_soon.
	CategoryInvoiceOverdue Category = "invoice_overdue"

	// CategoryChequeBounced — a customer's cheque came back
	// (ChequeBouncedV1 subscriber). Routed to the rep who owns the customer.
	CategoryChequeBounced Category = "cheque_bounced"

	// CategoryPurchaseOrderOverdue — a purchase order is past its expected date
	// (purchase.order_overdue.v1, the daily scan).
	CategoryPurchaseOrderOverdue Category = "purchase_order_overdue"

	// CategoryPurchaseBillDue — a supplier bill falls due soon or is overdue
	// (purchase.bill_due.v1, the daily scan).
	CategoryPurchaseBillDue Category = "purchase_bill_due"

	// CategoryPurchaseJobWorkReturnDue — job-work inputs are due back within 30 days or overdue
	// (purchase.job_work_return_due.v1), told to the readers of job work.
	CategoryPurchaseJobWorkReturnDue Category = "purchase_job_work_return_due"

	// CategoryEmailChange — the recipient's sign-in email was changed (an admin's edit or
	// an approved request), or their email-change request was denied (ADR 0078; no email
	// is sent, the inbox is how the member learns it).
	CategoryEmailChange Category = "email_change"

	// CategoryMembersAdded — people were added to report to the recipient (a manager who was Active
	// at registration), one summary per event, on both the manual and the import path
	// (identity.members_registered.v1, owner decision D4). Named for what it covers (it was members_imported while only the import path existed);
	// the notice carries no author (a staff import's operator is never shown, ADR 0076).
	CategoryMembersAdded Category = "members_added"

	// CategoryMemberSignedInElsewhere — a member of the recipient's company signed in on another device,
	// ending their login's earlier session (one device per login, ADR 0079 amendment fix round 1;
	// identity.person_session_started.v1), told to the members who may switch them off or mark them as
	// left and their manager. Other companies of the person are never told.
	CategoryMemberSignedInElsewhere Category = "member_signed_in_elsewhere"

	// CategoryAccountSecurity — a security notice about the recipient's own sign-in: LeadKart staff
	// reset their second factor, or one of their recovery codes was used (staff two-step sign-in,
	// identity.mfa_reset.v1 and identity.mfa_recovery_code_used.v1).
	CategoryAccountSecurity Category = "account_security"

	// CategoryMarketplaceAllowance — a company's free lead allowance is running low or used up, or its daily purchase cap is
	// reached (platform.lead_purchase_charged.v1), told to the holders of marketplace.leads.purchase.
	CategoryMarketplaceAllowance Category = "marketplace_allowance"

	// CategoryExport — a file the recipient asked for is ready to download, or could not be built
	// (exports.export_ready.v1 and exports.export_failed.v1, ADR 0094).
	CategoryExport Category = "export"

	// People (PBI-31): requests go to who decides them, outcomes and reminders to the member.
	CategoryLeaveRequest                Category = "leave_request"
	CategoryLeaveDecided                Category = "leave_decided"
	CategoryAttendanceCorrection        Category = "attendance_correction"
	CategoryAttendanceCorrectionDecided Category = "attendance_correction_decided"
	CategoryDailyReportDue              Category = "daily_report_due"
	CategoryDailyReportReturned         Category = "daily_report_returned"
	CategoryPerformanceReviewShared     Category = "performance_review_shared"
	CategoryWorkItemReview              Category = "work_item_review"
	CategoryWorkItemReturned            Category = "work_item_returned"
	CategoryWorkItemDueSoon             Category = "work_item_due_soon"

	// PBI-50: a company drug licence near or past its end date, a customer payment recorded, an import
	// finished, and bought marketplace leads waiting for someone.
	CategoryLicenceExpiry   Category = "licence_expiry"
	CategoryPaymentReceived Category = "payment_received"
	CategoryImportDone      Category = "import_done"
	CategoryNewLead         Category = "new_lead"
)

// String returns the wire form.
func (c Category) String() string { return string(c) }

var categories = []Category{
	CategoryLeadAssigned, CategoryLeadConverted, CategoryOrderConfirmed,
	CategoryOrderDelivered, CategoryWorkItemAssigned, CategoryWorkItemOverdue,
	CategoryStockExpiring, CategoryStockBelowReorder, CategoryReminder,
	CategoryMemberHandover, CategoryTargetSet, CategoryApprovalRequested,
	CategoryApprovalDecided, CategoryInvoiceDueSoon, CategoryInvoiceOverdue,
	CategoryChequeBounced, CategoryPurchaseOrderOverdue, CategoryPurchaseBillDue,
	CategoryPurchaseJobWorkReturnDue, CategoryEmailChange, CategoryMembersAdded,
	CategoryMemberSignedInElsewhere, CategoryAccountSecurity, CategoryMarketplaceAllowance,
	CategoryExport, CategoryLeaveRequest, CategoryLeaveDecided,
	CategoryAttendanceCorrection, CategoryAttendanceCorrectionDecided, CategoryDailyReportDue,
	CategoryDailyReportReturned, CategoryPerformanceReviewShared, CategoryWorkItemReview,
	CategoryWorkItemReturned, CategoryWorkItemDueSoon, CategoryLicenceExpiry,
	CategoryPaymentReceived, CategoryImportDone, CategoryNewLead,
}

// Categories is the closed catalogue, in the order the preferences list shows it.
func Categories() []Category { return slices.Clone(categories) }

// IsValid reports whether c is in the closed catalogue.
func (c Category) IsValid() bool { return slices.Contains(categories, c) }

// Mutable reports whether a member may switch these notices off: notices about the safety of a sign-in
// always arrive.
func (c Category) Mutable() bool {
	switch c {
	case CategoryAccountSecurity, CategoryEmailChange, CategoryMemberSignedInElsewhere:
		return false
	}
	return c.IsValid()
}

// ParseCategory turns an untrusted string into a Category or returns
// [ErrInvalid].
func ParseCategory(raw string) (Category, error) {
	c := Category(raw)
	if !c.IsValid() {
		return "", fmt.Errorf("%w: category %q not in catalogue", ErrInvalid, raw)
	}
	return c, nil
}
