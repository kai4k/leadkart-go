package subscribers

import (
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// Idempotent by subscriber-files: this file holds constants only, no handler; each
// subscriber that uses them declares its own idempotency strategy.

// The source types the subscribers write (notifications.source_entity_type), each the key the web's
// target is derived from (notification.TargetOf). Every subscriber names its source through these;
// TestEverySourceTypeHasATarget fails on one the target list does not know (review GOR-M8), so a new
// subscriber never silently ships notices without a page.
const (
	SourceLead      = "lead"
	SourceLeadBatch = "lead_batch"
	// SourceReminder is a due follow-up; its source id opens with the lead (the notice opens the lead), then the
	// reminder and its due time.
	SourceReminder                 = "reminder"
	SourceWorkItem                 = "work_item"
	SourceOrder                    = "order"
	SourceTargetPlan               = "target_plan"
	SourceApprovalRequest          = "approval_request"
	SourceInvoiceDueSoon           = "invoice_due_soon"
	SourceInvoiceOverdue           = "invoice_overdue"
	SourceChequeBounced            = "cheque_bounced"
	SourceBatchExpiryTier          = "batch_expiry_tier"
	SourceBatchExpired             = "batch_expired"
	SourceProductReorder           = "product_reorder"
	SourcePurchaseOrderOverdue     = "purchase_order_overdue"
	SourcePurchaseBillDue          = "purchase_bill_due"
	SourcePurchaseJobWorkReturnDue = "purchase_job_work_return_due"
	// SourceOpeningReceivableDueSoon / SourceOpeningReceivableOverdue are the invoice alerts of an opening
	// receivable (the old books' open bill, preflight M4): same categories, the opening as the target.
	SourceOpeningReceivableDueSoon = "opening_receivable_due_soon"
	SourceOpeningReceivableOverdue = "opening_receivable_overdue"
	// SourcePurchaseOpeningPayableDue is the due-bill alert of an opening payable (preflight M4): same
	// category, the payables list as the target (an opening payable has no page of its own).
	SourcePurchaseOpeningPayableDue = "purchase_opening_payable_due"
	SourceHandoverAdmin             = "member_handover_admin"
	SourceHandoverLead              = "member_handover_lead"
	SourceHandoverApprover          = "member_handover_approver"
	SourceHandoverReport            = "member_handover_report"
	SourceHandoverReceiverLeads     = sourceHandoverReceiver + "leads"
	SourceHandoverReceiverTasks     = sourceHandoverReceiver + "tasks"
	SourceEmailChanged              = "email_changed"
	SourceEmailChangeDenied         = "email_change_denied"
	// SourceEmailChangeRequested is a company's email-change request, told to its approvers;
	// SourceStaffEmailChangeRequested one LeadKart staff decide, told to staff.
	SourceEmailChangeRequested      = "email_change_request"
	SourceStaffEmailChangeRequested = "staff_email_change_request"
	// SourceMembersAdded is a registration event (a manual add or an import chunk), told to the managers it adds reports to.
	SourceMembersAdded = "members_added"
	// SourceMemberSignedInElsewhere is a member's login signing in on another device and ending its earlier
	// session, told to that company (one device per login); the source id opens with the membership.
	SourceMemberSignedInElsewhere = "member_signed_in_elsewhere"
	// SourceMfaReset and SourceMfaRecoveryCodeUsed are the security notices of the staff two-step
	// sign-in, told to the person (their account page).
	SourceMfaReset            = "mfa_reset"
	SourceMfaRecoveryCodeUsed = "mfa_recovery_code_used"
	// SourceMfaCodeLockout, SourceMfaReplaced and SourceMfaRecoveryCodesRegenerated are the notices of a
	// lock on the second-factor codes and of the person's own factor changes (review sec2
	// I-3, M-10).
	SourceMfaCodeLockout              = "mfa_code_lockout"
	SourceMfaReplaced                 = "mfa_replaced"
	SourceMfaRecoveryCodesRegenerated = "mfa_recovery_codes_regenerated"
	// SourceMfaWrongCodes is the notice of wrong codes that set no lock (round 5, F1b).
	SourceMfaWrongCodes = "mfa_wrong_codes"
	// SourceExport is a finished or failed export, told to its requester; the source id is the export.
	SourceExport = "export"
	// The People notices; a due daily report has no record yet, so it opens the member's day.
	SourceLeaveRequest         = "leave_request"
	SourceAttendanceCorrection = "attendance_correction"
	SourceDailyReport          = "daily_report"
	SourceDailyReportDue       = "daily_report_due"
	SourcePerformanceReview    = "performance_review"
	// SourceReceipt is a customer's payment; SourceDrugLicenceExpiry the company's own licence lapsing
	// (its source id opens with the licence). A finished import's is notification.ImportDoneSourcePrefix
	// and the kind.
	SourceReceipt           = "receipt"
	SourceDrugLicenceExpiry = "drug_licence_expiry"
)

// SourceTypes is every source type the subscribers write.
func SourceTypes() []string {
	types := []string{
		SourceLead, SourceLeadBatch, SourceReminder, SourceWorkItem, SourceOrder, SourceTargetPlan, SourceApprovalRequest,
		SourceInvoiceDueSoon, SourceInvoiceOverdue, SourceChequeBounced, SourceBatchExpiryTier, SourceBatchExpired,
		SourceProductReorder, SourcePurchaseOrderOverdue, SourcePurchaseBillDue, SourcePurchaseJobWorkReturnDue, SourceHandoverAdmin, SourceHandoverLead,
		SourceHandoverApprover, SourceHandoverReport, SourceHandoverReceiverLeads, SourceHandoverReceiverTasks,
		SourceEmailChanged, SourceEmailChangeDenied, SourceEmailChangeRequested, SourceStaffEmailChangeRequested,
		SourceMembersAdded, SourceMemberSignedInElsewhere, SourceOpeningReceivableDueSoon, SourceOpeningReceivableOverdue,
		SourcePurchaseOpeningPayableDue,
		SourceLeaveRequest, SourceAttendanceCorrection, SourceDailyReport, SourceDailyReportDue, SourcePerformanceReview,
		SourceReceipt, SourceDrugLicenceExpiry,
	}
	for _, k := range bulkimport.Kinds() {
		types = append(types, notification.ImportDoneSourcePrefix+string(k))
	}
	return types
}
