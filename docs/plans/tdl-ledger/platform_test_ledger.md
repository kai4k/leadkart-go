# TDL test ledger: platform

path | verdict | reason | where the check is proven now

- internal/platform/app/arch_test.go | keep | gate or wire contract | here
- internal/platform/app/command/approve_upload_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/checkout_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/create_unverified_contact_test.go | merge/delete | dropped Persists+Drains, RepositoryErrorBubbles (load-save/wrap glue) and failingContactRepo; claim/mark/lock orchestration kept | domain unverifiedcontact TestNew_HappyPath
- internal/platform/app/command/edit_listing_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/follow_do_not_contact_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/import_contacts_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/initialise_lead_account_test.go | delete/keep | kept replay path; dropped create, bad input, rename | domain TestNewForTenant_PaidAndEmpty, TestRename_KeepsSlug
- internal/platform/app/command/link_purchase_to_crm_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/log_verification_call_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/publish_lead_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/lead_purchase_seed_fixtures_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/reject_unverified_contact_test.go | delete | load-call-save handler | domain TestMarkRejected_*, TestDoNotContact_BlocksCallsAndVerify
- internal/platform/app/command/request_purchase_test.go | delete/keep | dropped request, fail, opposite-answer and two chained-saga tests; charge/confirm orchestration kept | domain TestRequestPurchase_*, TestFailPurchase_ReleasesTheSlot, TestConfirmAndFail_*; each saga step by its handler test
- internal/platform/app/command/retry_purchase_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/set_entitlement_test.go | move/keep | field-name refusals moved to domain; kept account creation paths | domain TestNewEntitlement_Rules (now asserts field), TestSetEntitlement_RecordsWhoAndWhy
- internal/platform/app/command/unlist_lead_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/verify_unverified_contact_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/command/verify_upload_contacts_test.go | keep | orchestration (or shared helpers) | here
- internal/platform/app/query/browse_marketplace_test.go | keep | cursor per sort, quote and since logic | here
- internal/platform/app/query/catalogue_test.go | delete/keep | kept per-sort cursor switch; dropped forwarding get/tiers | glue
- internal/platform/app/query/entitlements_test.go | delete/keep | kept per-sort cursor; dropped not-found forward | glue
- internal/platform/app/query/lead_account_test.go | delete/keep | kept IST-day and no-account paths; dropped Block wrapper table | domain TestCharge_* (Refusal)
- internal/platform/app/query/lead_detail_test.go | merge | kept discount calculation as one table; dropped forwarding reads | TestVolumeDiscountBps
- internal/platform/app/query/list_purchases_test.go | delete | forwarding + stalled rule duplicate | app/query purchases_test stalled tests
- internal/platform/app/query/list_unverified_contacts_test.go | delete/keep | kept cursor/scan-budget/clock logic; dropped forwarding detail and call-list | glue
- internal/platform/app/query/purchases_test.go | keep | tenant/own-only boundary, masking, stalled | here
- internal/platform/app/query/uploads_test.go | delete/keep | kept derived state and counts; dropped cursor binding | pagination framework
- internal/platform/app/query/wallet_entries_test.go | delete | forwarding query | glue
- internal/platform/domain/contactupload/contactupload_test.go | keep | business rules, pure unit | here
- internal/platform/domain/donotcontact/donotcontact_test.go | keep | business rules, pure unit | here
- internal/platform/domain/leadaccount/entitlement_test.go | keep+ | now asserts refused field | here
- internal/platform/domain/leadaccount/leadaccount_test.go | keep+ | blank reason asserts field | here
- internal/platform/domain/leadform/leadform_test.go | keep | business rules, pure unit | here
- internal/platform/domain/platformlead/platformlead_test.go | keep | business rules, pure unit | here
- internal/platform/domain/unverifiedcontact/unverifiedcontact_test.go | keep | business rules, pure unit | here
- internal/platform/domain/verificationcall/verificationcall_test.go | keep | business rules, pure unit | here
- internal/platform/integrationevents/arch_test.go | keep | gate or wire contract | here
- internal/platform/integrationevents/edited_wire_test.go | keep | gate or wire contract | here
- internal/platform/integrationevents/tenant_wire_test.go | keep | gate or wire contract | here
internal/platform/ports/checkout_http_test.go | keep | ports' own refusals: cart parse, duplicate ids, paid-mode/assign gates (422/400/409/403) | here
internal/platform/ports/console_scope_arch_test.go | keep | only proof the console routes RejectTenantScope; /api/v1/platform/ is IGNORE in the scope table, so TestArch_EveryRouteIsScopeClassified does not require it | here
internal/platform/ports/contact_fault_test.go | keep (deadlock test moved out) | error-to-problem table stays; TestEdit_ADeadlockIsAWriteConflict is a command rule | moved to app/command/edit_unverified_contact_test.go
internal/platform/ports/dto_test.go | keep | lead form refusal mapping and purchase assign gates (purchase_prechecks.go); only proof | here
internal/platform/ports/errcodes_test.go | keep | upload fault error-to-problem mapping | here
internal/platform/ports/export_test.go | keep | test hook for parsePathUUID | n/a
internal/platform/ports/http_test.go | keep (deleted TestHandleVerify_AlreadyTerminal_409, junk var) | platform gate, purchase gate, parsers, route conflict/spec gates, shared fixtures | verify 409: TestContactFaults table row + app/command TestVerify_PromotesNewContactAndRefusesTerminalOnes
internal/platform/ports/listspecs_test.go | keep | list query parsing: sort/search/cursor/callback-queue refusals | here
internal/platform/ports/marketplace_browse_http_test.go | keep | filter/cursor parsing, DTO masking and omission, 404 mapping, permission | here
internal/platform/ports/marketplace_purchases_http_test.go | keep | filter parsing, IST ranges, permissions, wallet DTO after charges | here
internal/platform/ports/upload_http_test.go | keep | cursor binding per tenant and list (tenant boundary) | here
internal/platform/ports/wallet_http_test.go | keep | wallet DTO mapping and permission | here
internal/platform/ports/subscribers/contact_dnc_test.go | merge (8 cases into TestUnlistLeadOnDoNotContact_MapsTheEvent; replay-safe kept) | follow rules are app/domain | app/command TestFollowDoNotContact_EveryLeadOfTheNumberAppliesNewerVersionsOnly; domain/platformlead TestFollowDoNotContact_AppliesOnlyNewerVersions
internal/platform/ports/subscribers/crm_purchase_link_test.go | keep | event-to-command mapping (skip hand-typed lead, ack unknown purchase) | here
internal/platform/ports/subscribers/purchase_saga_test.go | keep | non-retryable mapping and replay-safe marking | here
internal/platform/ports/subscribers/tenant_registered_test.go | keep (deleted ReplayKeepsTheEntitlement) | event mapping and retry stay | app/command TestInitialiseLeadAccount_ReplayKeepsTheEntitlement
- internal/platform/adapters/account_capacity_integration_test.go | keep | SQL: only unanswered purchases count as pending | here
- internal/platform/adapters/browse_reader_integration_test.go | keep | browse/detail SQL, tenant exclusion, paging | here
- internal/platform/adapters/browse_reader_explain_integration_test.go | keep | query plan gate | here
- internal/platform/adapters/catalogue_reader_explain_integration_test.go | keep | query plan gate | here
- internal/platform/adapters/contact_upload_integration_test.go | keep | upload round trip, duplicate first chunk, read-model SQL, consent ordering, plan gate | here
- internal/platform/adapters/contactsqlgen/contactsqlgen_test.go | keep | only check of generator staleness/render | here
- internal/platform/adapters/do_not_contact_integration_test.go | keep | register reaches live twin, mark vs create race | here
- internal/platform/adapters/explain_seed_integration_test.go | keep | helper for plan gates | here
- internal/platform/adapters/export_test.go | keep | test export for walk planning | here
- internal/platform/adapters/fixture_integration_test.go | keep | shared fixture | here
- internal/platform/adapters/lead_account_reader_explain_integration_test.go | keep | query plan gate | here
- internal/platform/adapters/lead_account_reader_integration_test.go | keep | SQL: 9999-12-31 end date listed | here
- internal/platform/adapters/lead_account_repository_pg_integration_test.go | keep | ErrExists, ledger once per purchase, RLS, decline final | here
- internal/platform/adapters/mobile_registry_integration_test.go | keep | claim lock races and number holding | here
- internal/platform/adapters/platform_outbox_fixtures_test.go | keep | helper for outbox assertions | here
- internal/platform/adapters/platform_lead_listing_integration_test.go | keep | listing columns, saga round trip, RLS, outbox event | here
- internal/platform/adapters/platform_lead_repository_pg_integration_test.go | keep | buyer hydration, unique live purchase constraint | here
- internal/platform/adapters/purchase_list_explain_integration_test.go | keep | query plan gate | here
- internal/platform/adapters/purchase_list_integration_test.go | keep | read model SQL, RLS, filters, paging | here
- internal/platform/adapters/purchase_saga_concurrency_integration_test.go | keep | race | here
- internal/platform/adapters/row_lock_integration_test.go | keep | row lock | here
- internal/platform/adapters/saga_stall_integration_test.go | keep | stalled saga SQL | here
- internal/platform/adapters/unverified_contact_lock_integration_test.go | keep | lock race | here
- internal/platform/adapters/unverified_contact_paging_integration_test.go | keep | pagination SQL | here
- internal/platform/adapters/unverified_contact_reader_explain_integration_test.go | keep | sort/filter/callback behaviour plus plan gates | here
- internal/platform/adapters/unverified_contact_reader_pg_test.go | keep | unit: PII projection guard and adapter walk planning | here
- internal/platform/adapters/unverified_contact_repository_pg_integration_test.go | keep | outbox row, NULL tenant for platform events | here
- internal/platform/adapters/unverified_contact_scan_budget_integration_test.go | keep | scan budget, detail duplicate cap | here
- internal/platform/adapters/unverified_contact_swap_integration_test.go | keep | deadlock maps to ErrWriteConflict | here
- internal/platform/adapters/unverified_contact_walk_gate_integration_test.go | keep | plan and read-count gates | here
- internal/platform/adapters/verify_consent_integration_test.go | keep | consent round trip, publish replay idempotency | here
- internal/platform/ports/platform_access_integration_test.go | delete | HTTP database test in ports/; identity's rule | common/authn/scope_reason_test.go, company_settings_operator_test.go; common/permission/implication_test.go; identity/adapters/audit_tenant_filter_integration_test.go, audit_reader_pg_integration_test.go TestAuditReaderPG_ListPlatformAccessFilters; host/write_audit_integration_test.go (403)
- internal/platform/ports/platform_actor_role_proofs_integration_test.go | delete | authority rules | identity/domain/authority actor_test.go, policy_test.go
- internal/platform/ports/platform_attribution_integration_test.go | delete | attribution | common/authn/write_audit_test.go, common/messaging/actor_metadata_test.go, host/leaver_handover_wired_integration_test.go
- internal/platform/ports/platform_company_names_integration_test.go | delete | query plus SQL | identity/app/query/company_names_test.go; identity/adapters/tenant_repository_pg_integration_test.go TestTenantRepository_ListPageCountsAndNames
- internal/platform/ports/platform_managed_names_integration_test.go | delete | authority rules | identity/domain/authority
- internal/platform/ports/platform_role_writes_integration_test.go | delete | authority rules | identity/domain/authority
- internal/platform/ports/platform_tenants_page_integration_test.go | delete | query plus SQL | identity/adapters TestTenantRepository_ListPageCountsAndNames; identity/app/query/search_test.go
- internal/platform/ports/catalogue_integration_test.go | delete | HTTP database test in ports/ | domain TestUnlistRelist, TestCurrentPrice_FollowsPurchaseCountAndOverride, TestVolumeDiscountBps; app TestUnlistRelist_Reasons, TestSetTier_RefusalsAndStamp, TestSetDiscountRule_RefusalsAndStamp, TestReverify_*; adapters/catalogue_reader_pg_integration_test.go; ports TestCatalogueFault_AnswersWhatTheCatalogueRefuses, TestCatalogueAndUploadRoutes_RefuseWhoMayNot
- internal/platform/ports/contact_upload_integration_test.go | delete | HTTP database test in ports/ | service/component_test.go TestComponent_UploadedBatchIsApprovedAndPublished; app TestImportContacts_*, TestApproveUpload_*; adapters/contact_upload_integration_test.go; ports/errcodes_test.go, TestCatalogueAndUploadRoutes_RefuseWhoMayNot
- internal/platform/ports/marketplace_browse_integration_test.go | delete | HTTP database test in ports/ | adapters TestBrowse_*, TestListPurchasesReader_*, TestWalletEntriesReader_ListsUsesAndNeverADeclinedOne; ports/marketplace_browse_http_test.go, wallet_http_test.go TestGetLeadWalletEntries_RefusesTheDeclinedKind; common/authn/tenant_scope_test.go
- internal/platform/ports/platform_integration_test.go | delete | HTTP database test in ports/ | service/component_test.go TestComponent_CalledContactIsSoldToACompany; domain TestRequestPurchase_SoldOutCountsPendingSlots; ports/http_test.go TestHandleCreate_Tenant_RefusedByRequirePlatform
- internal/platform/ports/testmain_integration_test.go | delete | no database tests left in ports/ | n/a
- internal/platform/service/component_test.go | new | module component tests | here
- internal/platform/adapters/catalogue_reader_pg_integration_test.go | new | catalogue filters, sorts, buyers, tier and discount writes (sabotage-checked) | here
- internal/host/hosttest/contact_upload.go | delete | only the deleted upload test used it | n/a
