package pagination

// The keys of the lists whose cursors are bound ([Binding]): each is the list's own name, "<module>.<list>", the registered spec's key where the list has
// one. A key is bound once, here, so a list's HTTP port (which decodes) and its reader (which mints) cannot disagree, and no two lists share one.
const (
	// orders
	ListOrdersOrders             = "orders.orders"
	ListOrdersQuotations         = "orders.quotations"
	ListOrdersCheques            = "orders.cheques"
	ListOrdersDepositSlips       = "orders.deposit_slips"
	ListOrdersReceivables        = "orders.receivables"
	ListOrdersApprovalsToDecide  = "orders.approvals.to_decide" // the box of what the caller may decide
	ListOrdersApprovalsMine      = "orders.approvals.mine"      // the box of the caller's own requests
	ListOrdersWriteOffs          = "orders.write_offs"
	ListOrdersCreditApplications = "orders.credit_applications"
	ListOrdersCustomerAccounts   = "orders.customer_accounts"
	ListOrdersReceipts           = "orders.receipts"
	ListOrdersInvoices           = "orders.invoices"
	ListOrdersSchemes            = "orders.schemes"
	ListOrdersPriceLists         = "orders.price_lists"
	// identity
	ListIdentityTenants                  = "identity.tenants"
	ListIdentityUsers                    = "identity.users"
	ListIdentityAuditEvents              = "identity.activity"
	ListIdentityMyAuditEvents            = "identity.my_audit_events"
	ListIdentityPlatformAccess           = "identity.platform_access"
	ListIdentityEmployeeDocuments        = "identity.employee_documents"
	ListIdentityReportingHistory         = "identity.reporting_history"
	ListIdentityPermissionRequests       = "identity.permission_requests"
	ListIdentityMyPermissionRequests     = "identity.my_permission_requests"
	ListIdentityEmailChangeRequests      = "identity.email_change_requests"
	ListIdentityMyEmailChangeRequests    = "identity.my_email_change_requests"
	ListIdentityStaffEmailChangeRequests = "identity.staff_email_change_requests"
	// inventory
	ListInventoryProducts       = "inventory.products"
	ListInventoryProductMoves   = "inventory.product_movements"
	ListInventoryBatches        = "inventory.batches"
	ListInventoryProductBatches = "inventory.product_batches"
	ListInventoryBatchMoves     = "inventory.batch_movements"
	ListInventoryStockChanges   = "inventory.stock_changes"
	ListInventoryStockCounts    = "inventory.stock_counts"
	ListInventoryMovements      = "inventory.movements"
	// crm
	ListCrmLeads               = "crm.leads"
	ListCrmLeadsBulk           = "crm.leads_bulk"
	ListCrmFollowUps           = "crm.follow_ups"
	ListCrmPendingReminders    = "crm.pending_reminders"
	ListCrmAssignmentHistory   = "crm.assignment_history"
	ListCrmCallLogs            = "crm.call_logs"
	ListCrmCalls               = "crm.calls"
	ListCrmCallsOldest         = "crm.calls_oldest"
	ListCrmLeadNotes           = "crm.lead_notes"
	ListCrmReminderAssignments = "crm.reminder_assignments"
	ListCrmClosedReminders     = "crm.closed_reminders"
	ListCrmCampaigns           = "crm.campaigns"
	ListCrmCampaignLeads       = "crm.campaign_leads"
	ListCrmWebEnquiries        = "crm.web_enquiries"
	// tasks
	ListTasksWorkItems   = "tasks.work_items"
	ListTasksSeries      = "tasks.series"
	ListTasksAssignments = "tasks.assignments"
	// dispatch
	ListDispatchConsignmentNotes = "dispatch.consignment_notes"
	// notifications
	ListNotificationsInbox = "notifications.inbox"
	// companysettings
	ListCompanySettingsBankAccounts = "companysettings.bank_accounts"
	ListCompanySettingsHistory      = "companysettings.history"
	// imports
	ListImportsImports = "imports.imports"
	ListImportsInbox   = "imports.inbox"
	// platform
	ListPlatformEntitlements     = "platform.entitlements"
	ListPlatformMarketplaceLeads = "platform.marketplace_leads"
	ListPlatformPurchases        = "platform.purchases"
	ListPlatformContactCalls     = "platform.contact_calls"
	ListPlatformWalletEntries    = "platform.wallet_entries"
	ListPlatformCatalogueLeads   = "platform.catalogue_leads"
	ListPlatformContactUploads   = "platform.contact_uploads"
	// purchase
	ListPurchaseOrders        = "purchase.orders"
	ListPurchaseReceipts      = "purchase.receipts"
	ListPurchaseBills         = "purchase.bills"
	ListPurchasePayables      = "purchase.payables"
	ListPurchaseDebitNotes    = "purchase.debit_notes"
	ListPurchaseStatement     = "purchase.supplier_statement"
	ListPurchaseJobWork       = "purchase.job_work"
	ListPurchaseSuppliers     = "purchase.suppliers"
	ListPurchaseMaterials     = "purchase.materials"
	ListPurchaseMaterialMoves = "purchase.material_movements"
	ListPurchaseCreditApps    = "purchase.credit_applications"
	ListPurchasePayments      = "purchase.supplier_payments"
	// people
	ListPeopleAttendanceDays        = "people.attendance_days"
	ListPeopleAttendanceCorrections = "people.attendance_corrections"
	ListPeopleSignIns               = "people.sign_ins"
	ListPeopleAttendanceRegister    = "people.attendance_register"
	ListPeopleAttendanceMonth       = "people.attendance_register_month"
	ListPeopleLeaveRequests         = "people.leave_requests"
	ListPeopleLeaveBalances         = "people.leave_balances"
	ListPeopleDailyReports          = "people.daily_reports"
	ListPeopleReviews               = "people.reviews"
	ListPeopleReviewBoard           = "people.review_board"
	ListPeopleTeamToday             = "people.team_today"
	// analytics
	ListAnalyticsLeaderboard = "analytics.leaderboard"
	// platform
	ListPlatformUnverifiedContacts = "platform.unverified_contacts"
)
