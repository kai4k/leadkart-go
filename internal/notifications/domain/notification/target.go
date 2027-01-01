package notification

import (
	"regexp"
	"strings"
)

// Target is the record a notification is about, structured for the web (INB-C2): Kind names the page
// family and ID the record, so the web maps kind to its own route and never parses Go's source keys
// (several carry a date or a tier for the dedup window: `productID:2026-11-30`, `batchID:90`).
//
// ID is set where the record's own id may stand in a URL (web rule 10: records such as a lead, an
// order, an invoice), and for [TargetTeamMember], whose member id the web opens as page state, never in
// a URL (people are never in URLs). Never a person or a company id. A kind without a record (the team
// page, the permission-request box) has no ID.
type Target struct {
	Kind string
	ID   string
}

// The target kinds. Wire-stable: the web switches on them.
const (
	TargetLead            = "lead"
	TargetLeads           = "leads"
	TargetLeadBatch       = "lead_batch"
	TargetLeadHandover    = "lead_handover"
	TargetWorkItem        = "work_item"
	TargetTasks           = "tasks"
	TargetOrder           = "order"
	TargetInvoice         = "invoice"
	TargetCheque          = "cheque"
	TargetApprovalRequest = "approval_request"
	TargetTargets         = "targets"
	TargetBatch           = "batch"
	TargetProduct         = "product"
	TargetPurchaseOrder   = "purchase_order"
	TargetPurchaseBill    = "purchase_bill"
	// TargetJobWorkChallan is a job-work challan; ID is its id (GET /purchase/job-work-challans/{id}).
	TargetJobWorkChallan     = "job_work_challan"
	TargetTeam               = "team"
	TargetPermissionRequests = "permission_requests"
	// TargetAccount is the member's own account page: their sign-in email and their
	// email-change requests (ADR 0078).
	TargetAccount = "account"
	// TargetEmailChangeRequest is an email-change request in the company's approvals; the
	// staff one is the same request in the operator's queue (ADR 0078).
	TargetEmailChangeRequest      = "email_change_request"
	TargetStaffEmailChangeRequest = "staff_email_change_request"
	// TargetTeamMember is one member in Team; ID is the membership id, which the web opens as page
	// state, never in a URL (owner decision 4: a person who signed in to another company).
	TargetTeamMember = "team_member"
	// TargetOpeningReceivable is an opening receivable, what a customer owed at the cut-over (preflight M4):
	// ID is its id (GET /orders/opening-receivables/{id}).
	TargetOpeningReceivable = "opening_receivable"
	// TargetOpeningPayable is an opening payable, what the company owed a supplier at the cut-over (preflight M4):
	// ID is its id (GET /purchase/opening-payables/{id}).
	TargetOpeningPayable = "opening_payable"
	// TargetMarketplace is the lead marketplace, the page of the company's allowance and purchases.
	TargetMarketplace = "marketplace"
	// TargetExport is a file the recipient asked for; ID is the export's id (GET /exports/{id}).
	TargetExport = "export"
	// People records (PBI-31); TargetMyDay is the member's own day page.
	TargetLeaveRequest         = "leave_request"
	TargetAttendanceCorrection = "attendance_correction"
	TargetDailyReport          = "daily_report"
	TargetPerformanceReview    = "performance_review"
	TargetMyDay                = "my_day"
	// TargetReceipt is a customer's payment; TargetImport a finished import (the source type names its
	// kind); TargetCompanyLicences the company's drug licences page.
	TargetReceipt         = "receipt"
	TargetImport          = "import"
	TargetCompanyLicences = "company_licences"
	// TargetMarketplaceLead is a lead on sale; ID is its id (GET /marketplace/leads/{id}).
	TargetMarketplaceLead = "marketplace_lead"
)

// TargetKinds is the closed list of kinds (the OpenAPI enum).
func TargetKinds() []string {
	return []string{
		TargetLead, TargetLeads, TargetLeadBatch, TargetLeadHandover, TargetWorkItem, TargetTasks, TargetOrder, TargetInvoice,
		TargetCheque, TargetApprovalRequest, TargetTargets, TargetBatch, TargetProduct, TargetPurchaseOrder,
		TargetPurchaseBill, TargetTeam, TargetPermissionRequests, TargetAccount, TargetEmailChangeRequest,
		TargetStaffEmailChangeRequest, TargetTeamMember, TargetOpeningReceivable, TargetOpeningPayable, TargetMarketplace, TargetJobWorkChallan, TargetExport,
		TargetLeaveRequest, TargetAttendanceCorrection, TargetDailyReport, TargetPerformanceReview, TargetMyDay,
		TargetReceipt, TargetImport, TargetCompanyLicences, TargetMarketplaceLead,
	}
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// recordKinds maps a source type whose source id opens with the record's id (optionally followed by
// ":" and a dedup suffix) to its target kind.
var recordKinds = map[string]string{
	"lead":                           TargetLead,
	"lead_batch":                     TargetLeadBatch,
	"reminder":                       TargetLead,
	"work_item":                      TargetWorkItem,
	"order":                          TargetOrder,
	"approval_request":               TargetApprovalRequest,
	"invoice_due_soon":               TargetInvoice,
	"invoice_overdue":                TargetInvoice,
	"cheque_bounced":                 TargetCheque,
	"batch_expiry_tier":              TargetBatch,
	"batch_expired":                  TargetBatch,
	"product_reorder":                TargetProduct,
	"purchase_order_overdue":         TargetPurchaseOrder,
	"purchase_bill_due":              TargetPurchaseBill,
	"purchase_job_work_return_due":   TargetJobWorkChallan,
	"member_handover_receiver_leads": TargetLeadHandover,
	"email_change_request":           TargetEmailChangeRequest,
	"staff_email_change_request":     TargetStaffEmailChangeRequest,
	"member_signed_in_elsewhere":     TargetTeamMember,
	"opening_receivable_due_soon":    TargetOpeningReceivable,
	"opening_receivable_overdue":     TargetOpeningReceivable,
	"purchase_opening_payable_due":   TargetOpeningPayable,
	"export":                         TargetExport,
	"leave_request":                  TargetLeaveRequest,
	"attendance_correction":          TargetAttendanceCorrection,
	"daily_report":                   TargetDailyReport,
	"performance_review":             TargetPerformanceReview,
	"receipt":                        TargetReceipt,
	"marketplace_lead":               TargetMarketplaceLead,
}

// pageKinds maps a source type that points at a page, not a record, to its kind.
var pageKinds = map[string]string{
	"target_plan":                    TargetTargets,
	"member_handover_receiver_tasks": TargetTasks,
	"member_handover_admin":          TargetTeam,
	"member_handover_report":         TargetTeam,
	"member_handover_lead":           TargetLeads,
	"member_handover_approver":       TargetPermissionRequests,
	"email_changed":                  TargetAccount,
	"email_change_denied":            TargetAccount,
	"members_added":                  TargetTeam,
	"mfa_reset":                      TargetAccount,
	"mfa_recovery_code_used":         TargetAccount,
	"marketplace_allowance":          TargetMarketplace,
	"daily_report_due":               TargetMyDay,
	"drug_licence_expiry":            TargetCompanyLicences,
}

// ImportDoneSourcePrefix opens the source type of a finished import, followed by the import's kind.
const ImportDoneSourcePrefix = "import_done_"

// TargetOf derives the target from a notification's source type and id; ok is false for a source the
// web has no page for (a manual notice, or a type this list does not know yet).
func TargetOf(sourceType, sourceID string) (Target, bool) {
	if kind, ok := pageKinds[sourceType]; ok {
		return Target{Kind: kind}, true
	}
	kind, ok := recordKinds[sourceType]
	if strings.HasPrefix(sourceType, ImportDoneSourcePrefix) {
		kind, ok = TargetImport, true
	}
	if !ok {
		return Target{}, false
	}
	id, _, _ := strings.Cut(sourceID, ":")
	if !uuidRE.MatchString(id) {
		return Target{Kind: kind}, true
	}
	return Target{Kind: kind, ID: strings.ToLower(id)}, true
}

// Target is the record or page this notification is about ([TargetOf]).
func (n *Notification) Target() (Target, bool) { return TargetOf(n.sourceEntityType, n.sourceEntityID) }
