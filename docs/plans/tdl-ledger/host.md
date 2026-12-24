# TDL ledger: internal/host, cmd, scripts

| path | verdict | reason | where proven |
|---|---|---|---|
| cmd/bootstrap/seed_integration_test.go | keep, pruned | MissingEnv_NoOp only tested a test shim | none: env skip in run() is untested |
| cmd/bootstrap/seed_test.go | keep, pruned | vacuous env test and argon2 duplicate removed | identity/app/argon2/argon2_test.go |
| cmd/bootstrap/stamps_integration_test.go | keep | tests the command or tool itself | - |
| cmd/bootstrap/testmain_integration_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/client/client_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/client/routes_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/main_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/run/result_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/run/run_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/run/taken_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/workbook/layout_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/workbook/members_catalog_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/workbook/normalise_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/workbook/read_test.go | keep | tests the command or tool itself | - |
| cmd/import-workbook/workbooktest/workbooktest_test.go | keep | tests the command or tool itself | - |
| cmd/internal/selfprobe/selfprobe_test.go | keep | tests the command or tool itself | - |
| cmd/mfa-keys/reseal_integration_test.go | keep | tests the command or tool itself | - |
| cmd/mfa-reset/reset_integration_test.go | keep | tests the command or tool itself | - |
| cmd/migrate/main_test.go | keep | tests the command or tool itself | - |
| cmd/worker/main_test.go | keep | tests the command or tool itself | - |
| cmd/worker/remedies_test.go | keep | tests the command or tool itself | - |
| cmd/worker/replay_command_test.go | keep | tests the command or tool itself | - |
| cmd/worker/run_integration_test.go | keep | tests the command or tool itself | - |
| cmd/worker/telemetry_wiring_test.go | keep | tests the command or tool itself | - |
| cmd/worker/wire_router_test.go | keep | tests the command or tool itself | - |
| internal/host/approvals_notifications_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/argon_gate_wiring_test.go | move | identity-only static scan of service.go | internal/identity/service/argon_gate_wiring_test.go |
| internal/host/commerce_integrity_fix_integration_test.go | delete | one-module rules | orders adapters TestMoneyLock_ConcurrentCreditNotesCannotExceedTheInvoice and lower tests above |
| internal/host/commerce_integrity_integration_test.go | delete | 10 one-module rules | orders app TestPackOrder_RefusesWhatDispatchWouldRefuse, token_saga, TestMintCreditNote_CountsTheNotesAlreadyIssued; domain token/payment/textlimit/HSN tests; inventory adapters TestProductRepository_KeepsAZeroGSTRate; inventory/ports TestInventoryHTTP_ThePublicMovementRouteRefusesTheSagasTypes; dispatch/ports TestWriteInvalid_ATextOverItsLimitNamesTheRule; idempotency TestMiddleware_NoContentAnswerIsStoredAndReplayed |
| internal/host/company_settings_replicas_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/cross_tenant_integration_test.go | keep, trimmed | kept: cross-company tenant/user/role refusals under real gates and RLS, no-token 401, platform bypass and list, access token never stored. Deleted or moved: the other ten tests | SessionRevokeBlocked: app TestRevokeSession_CrossPerson_ReturnsNotFound + ports TestHandleRevokeSession_UnknownSessionIs404; PlatformGate_TenantAdminBlocked: ports/platform_refusals_http_test.go; RegisterTenant_OwnerActiveElsewhere: app TestRegisterTenant_OwnerActiveElsewhereGetsTheirOwnLoginHere; TenantAdmin_SelfServicePath and Impersonation_Lifecycle: service/component_test.go + app and ports tests; OperatorIsolation: identitytest.ImpersonationStoreContract (ListByOperator); RejectsShortReason, ChangePassword_RejectsWrongCurrent, EmailLinkRoutesAreGone: moved to ports/impersonation_wire_http_test.go; PlatformStats counts: adapters TestPlatformStats_CountsCompaniesPeopleAndActiveMembers |
| internal/host/cursor_keys_test.go | keep | host wiring or cross-module journey | - |
| internal/host/dispatch_reasons_contract_test.go | keep | host wiring or cross-module journey | - |
| internal/host/dispatch_saga_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/document_settings_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/documents_wired_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/drug_licences_integration_test.go | delete | identity routes; rules and SQL proven below; hosttest/drug_licences.go went with it | domain/companylicence tests; app command and query drug_licences_test.go; adapters TestCompanyLicenceRepository_LimitDuplicateAndTenantIsolation; ports TestDrugLicenceRefusals_StatusAndCode; gates: the kept cross_tenant tests share the wrapper |
| internal/host/export_audit_gate_test.go | keep | host wiring or cross-module journey | - |
| internal/host/export_audit_test.go | keep | host wiring or cross-module journey | - |
| internal/host/export_file_audit_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/export_test.go | keep | host wiring or cross-module journey | - |
| internal/host/flow_integration_test.go | delete | register, login, refresh, logout journey | service TestComponent_OwnerSignsInChangesTheTemporaryPasswordAndSignsOut; app TestRefresh_ReuseDetected_RevokesFamilyAndReturnsRejected and TestLogin_UnknownEmail_ReturnsInvalidCredentials; ports/signin_refusals_http_test.go |
| internal/host/impersonation_janitor_test.go | keep | host wiring or cross-module journey | - |
| internal/host/impersonation_store_pg_integration_test.go | keep, trimmed | two janitors over one table stays (the janitor lives in host); the two rollback tests are identity SQL | internal/identity/adapters/impersonation_store_pg_integration_test.go |
| internal/host/import_conformance_integration_test.go | merge | retry test folded into the cascade journey | TestImportInbox_CascadeCrossesModules |
| internal/host/imports_wiring_test.go | keep | host wiring or cross-module journey | - |
| internal/host/known_device_wiring_test.go | keep | host wiring or cross-module journey | - |
| internal/host/late_event_replay_wiring_test.go | keep | host wiring or cross-module journey | - |
| internal/host/lead_purchase_saga_integration_test.go | keep, pruned | buy and operator-read journeys stay | platform domain/app (TestCharge_*, TestCheckout_*, TestRetryPurchase_*), platform/adapters purchase saga tests, platform/ports marketplace_http_test.go, idempotency |
| internal/host/leaver_handover_wired_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/main_test.go | keep | host wiring or cross-module journey | - |
| internal/host/marketplace_integration_test.go | keep, pruned | one-module cases removed | platform domain/app/ports, adapters TestLeadAccountReader_PagesEverySortWithNoRowTwice, ports entitlement_http_test.go |
| internal/host/mfa_wiring_test.go | keep | host wiring or cross-module journey | - |
| internal/host/money_ids_v7_test.go | keep, pruned | wiring scan stays; ordering moved | common/ids TestNewV7_IncreasesInMintOrder |
| internal/host/one_todo_integration_test.go | delete | call-log window is CRM rule | crm/ports TestLogCall_CallbackWindowBothOrNeither; crm/adapters TestCallLogRepository_KeepsTheCallbackWindow |
| internal/host/platform_access_audit_test.go | keep | host wiring or cross-module journey | - |
| internal/host/platform_route_gates_wiring_test.go | keep | host wiring or cross-module journey | - |
| internal/host/platform_tenant_wiring_test.go | keep | host wiring or cross-module journey | - |
| internal/host/public_chain_test.go | keep | host wiring or cross-module journey | - |
| internal/host/purchase_receipt_cancel_integration_test.go | keep, pruned | refusals are purchase rules | purchase app tests |
| internal/host/purchase_saga_integration_test.go | keep, pruned | cross-module legs stay; raw SQL removed | purchase domain/app/adapters tests; purchasetest probes |
| internal/host/ratelimit_wiring_test.go | keep | host wiring or cross-module journey | - |
| internal/host/record_search_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/route_ratelimit_test.go | keep | host wiring or cross-module journey | - |
| internal/host/run_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/served_handler_test.go | keep | host wiring or cross-module journey | - |
| internal/host/stock_alert_delivery_integration_test.go | keep, trimmed | delivery journey stays; RecipientsAreActiveMembersOnly deleted | internal/identity/adapters TestActiveSuperUsers_OnlyActiveMembersWithALiveSuperAdminRole now also excludes the leaver from ActiveMembershipsHoldingAny |
| internal/host/supply_integration_test.go | delete | platform supply rules | platform domain/app/adapters tests; platform/ports contact_fault_test.go and http_test.go; platform/service TestComponent_DoNotContactTakesTheLeadOffTheMarketplace, TestComponent_CalledContactIsSoldToACompany |
| internal/host/testmain_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/wire_home_internal_test.go | keep | host wiring or cross-module journey | - |
| internal/host/wire_host_test.go | keep | host wiring or cross-module journey | - |
| internal/host/workbook_import_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/workbook_import_on_account_integration_test.go | keep | host wiring or cross-module journey | - |
| internal/host/write_audit_gate_test.go | keep | host wiring or cross-module journey | - |
| internal/host/write_audit_integration_test.go | keep | the two impersonation-session tests need the whole chain (stamp gate, CRM route, janitor) and ADR 0087 names them | - |
| internal/host/write_audit_prerouting_test.go | keep | host wiring or cross-module journey | - |
| internal/host/write_audit_test.go | keep | host wiring or cross-module journey | - |
| scripts/archrelaxations/relaxations/relaxations_test.go | keep | tests the command or tool itself | - |
| scripts/testaffected/main_test.go | keep | tests the command or tool itself | - |
| scripts/testlist/testlist_test.go | keep | tests the command or tool itself | - |
| scripts/testslices/main_test.go | keep | tests the command or tool itself | - |
