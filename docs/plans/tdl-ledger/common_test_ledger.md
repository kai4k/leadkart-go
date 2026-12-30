# TDL test ledger: internal/common

internal/common/authn/admin_tier_test.go | keep | only proof of our own logic at unit level
internal/common/authn/authn_test.go | merge | per-gate RequireAuth/permission/panic cases folded into 4 table tests
internal/common/authn/authority_test.go | keep | only proof of our own logic at unit level
internal/common/authn/authorize_decision_test.go | merge | receives the rows above; RequireAnyPermission_TenantAdmin deleted (TestPermissionGates + Satisfies reserved row)
internal/common/authn/authorize_test.go | merge | Satisfies rows and RequireTenantPermission rows moved into authorize_decision_test.go; OrSelf spellings into one table; tenant.admin gate test deleted (TestPermissionGates + Satisfies table)
internal/common/authn/company_settings_operator_test.go | keep | only proof of our own logic at unit level
internal/common/authn/export_audit_test.go | keep | only proof of our own logic at unit level
internal/common/authn/export_caller_test.go | keep | only proof of our own logic at unit level
internal/common/authn/idempotency_scope_test.go | keep | only proof of our own logic at unit level
internal/common/authn/impersonation_refusal_test.go | keep | only proof of our own logic at unit level
internal/common/authn/import_actor_test.go | keep | only proof of our own logic at unit level
internal/common/authn/import_kinds_test.go | keep | only proof of our own logic at unit level
internal/common/authn/member_key_test.go | keep | only proof of our own logic at unit level
internal/common/authn/platform_gate_test.go | keep | only proof of our own logic at unit level
internal/common/authn/platform_tenant_test.go | keep | only proof of our own logic at unit level
internal/common/authn/scope_policy_test.go | keep | only proof of our own logic at unit level
internal/common/authn/scope_reason_test.go | keep | only proof of our own logic at unit level
internal/common/authn/security_stamp_test.go | keep | only proof of our own logic at unit level
internal/common/authn/session_policy_test.go | keep | only proof of our own logic at unit level
internal/common/authn/step_up_window_test.go | keep | only proof of our own logic at unit level
internal/common/authn/tenant_scope_test.go | merge | error codes into TestTenantScope; EffectiveTenantID deleted (scope_policy_test.go TestEffectiveTenantID_FailsClosedWithoutBoundTenant)
internal/common/authn/unaudited_reads_test.go | keep | only proof of our own logic at unit level
internal/common/authn/write_audit_hardening_test.go | keep | only proof of our own logic at unit level
internal/common/authn/write_audit_prerouting_test.go | keep | only proof of our own logic at unit level
internal/common/authn/write_audit_test.go | keep | only proof of our own logic at unit level
internal/common/authorship/authorship_test.go | keep | only proof of our own logic at unit level
internal/common/actor/actor_test.go | keep | only proof of our own logic at unit level
internal/common/actclaim/actclaim_test.go | keep | only proof of our own logic at unit level
internal/common/tenancy/tenancy_test.go | merge | two panic tests into one table; String and key-collision tests deleted (language behaviour)
internal/common/permission/implication_test.go | merge | per-key tests folded into the three implication tables + TestPlatformKeys_AreReservedAndStandAlone
internal/common/permission/names_test.go | keep | only proof of our own logic at unit level
internal/common/permission/permission_test.go | merge | catalogue and value-object tests into TestCatalogue_CompanyNames; ImportPermissions_Catalogue kept (ADR 0081)
internal/common/hierarchy/hierarchy_test.go | keep | only proof of our own logic at unit level
internal/common/leadscope/leadscope_test.go | keep | own resolver logic, incl. ADR 0089 cited names
internal/common/leadscope/narrow_test.go | keep | only proof of our own logic at unit level
internal/common/leadscope/reach_test.go | keep | only proof of our own logic at unit level
internal/common/handover/handover_test.go | keep | only proof of our own logic at unit level
internal/common/config/captcha_test.go | keep | only proof of our own logic at unit level
internal/common/config/config_test.go | merge | defaults and env overrides into two tables; bad JWT key/proxy loads deleted (validate_test.go)
internal/common/config/devstack_test.go | keep | only proof of our own logic at unit level
internal/common/config/documents_test.go | keep | only proof of our own logic at unit level
internal/common/config/validate_test.go | merge | missing required scalars into one table; happy-path and rate-limit duplicates deleted (same file)
internal/common/pg/apply_credit_stock_release_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/companysettings_document_settings_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/crm_lead_notes_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/crm_lead_state_code_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/crm_reminders_lead_owner_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/dispatch_notes_customer_lead_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/documents_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/gst_slab_checks_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/identity_add_users_admin_tier_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/identity_drug_licences_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/identity_impersonation_sessions_kept_migration_integration_test.go | delete | GRANT restatement; head privileges in TestAppRoleHasPrivilegesOnEveryApplicationTable
internal/common/pg/identity_mfa_kept_migration_integration_test.go | delete | GRANT restatement; head privileges in TestAppRoleHasPrivilegesOnEveryApplicationTable
internal/common/pg/identity_pending_tenants_active_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/identity_role_tiers_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/import_down_guards_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/import_gap_downs_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/imports_kinds_widened_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/inactive_not_deleted_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/inventory_alert_tiers_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/inventory_return_to_maker_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/join_scope_integration_test.go | keep | our own logic/SQL (RLS, privileges, joins, counters, errors)
internal/common/pg/join_scope_test.go | keep | our own logic/SQL (RLS, privileges, joins, counters, errors)
internal/common/pg/marketplace_w2_migrations_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/membership_reports_to_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/migrations_roundtrip_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/migrations_test.go | keep, 20->14 | cut ApplyCleanly (roundtrip + forced-RLS + privilege tests), 3 column/table up-down-up tests and DeadLetterReplay grants down (DDL restatement, head in privilege matrix), AppRoleGrants down/up (roundtrip + FailsWhenRoleWasCreatedAfterMigrating)
internal/common/pg/opening_on_account_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/orders_advance_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/orders_drop_opening_cover_migration_integration_test.go | delete | catalog existence of a dropped function/index only (DDL restatement); apply/down covered by migrations_roundtrip_integration_test.go
internal/common/pg/orders_invoice_snapshot_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/orders_invoices_buyer_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/orders_invoices_issuer_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/orders_payments_customer_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/orders_payments_hand_kinds_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/orders_receipts_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/orders_sales_ledger_author_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/orders_stock_state_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/platform_browse_masks_migration_integration_test.go | delete | column/index counts, no data SQL (DDL restatement); roundtrip covers up/down
internal/common/pg/platform_contacts_supply_migration_integration_test.go | delete | counts + a CHECK that migration 20261226010008 later removes; roundtrip covers up/down
internal/common/pg/platform_do_not_contact_register_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/platform_lead_accounts_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/platform_lead_listing_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/platform_plan_gate_indexes_migration_integration_test.go | delete | index counts + generated lower() columns (DDL restatement); lookups exercised by platform/adapters unverified_contact_reader_explain and walk_gate tests
internal/common/pg/privileges_test.go | keep | our own logic/SQL (RLS, privileges, joins, counters, errors)
internal/common/pg/purchase_credit_applications_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/purchase_receipt_keys_migration_integration_test.go | delete | catalog PK shape only; roundtrip covers up/down (live-key race not proven at adapter: purchase owner)
internal/common/pg/purchase_supplier_payments_reference_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/query_counter_test.go | keep | our own logic/SQL (RLS, privileges, joins, counters, errors)
internal/common/pg/roles_name_unique_among_active_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/sqlstate_test.go | keep | our own logic/SQL (RLS, privileges, joins, counters, errors)
internal/common/pg/tasks_work_item_types_migration_integration_test.go | keep | proof of our data SQL, constraint, trigger or guarded down
internal/common/pg/testmain_integration_test.go | keep | package test setup
internal/common/pgconv/pgconv_test.go | merge 10->6 | own conversion rules, all assertions kept
internal/common/pgtest/explain_test.go | keep | our test harness and query-plan gate logic, each case a distinct rule
internal/common/pgtest/export_test.go | keep | our test harness and query-plan gate logic, each case a distinct rule
internal/common/pgtest/fixture_integration_test.go | keep | our test harness and query-plan gate logic, each case a distinct rule
internal/common/pgtest/lockwait_integration_test.go | keep | our test harness and query-plan gate logic, each case a distinct rule
internal/common/pgtest/pool_integration_test.go | keep | our test harness and query-plan gate logic, each case a distinct rule
internal/common/pgtest/server_integration_test.go | keep | our test harness and query-plan gate logic, each case a distinct rule
internal/common/pgtest/shared_integration_test.go | keep | our test harness and query-plan gate logic, each case a distinct rule
internal/common/pgtest/sortgate_integration_test.go | keep | our test harness and query-plan gate logic, each case a distinct rule
internal/common/pgtest/filler_rows_integration_test.go | keep | our test harness and query-plan gate logic, each case a distinct rule
internal/common/audit/writer_integration_test.go | keep | proof of our own logic/SQL at its level
internal/common/audit/writer_test.go | keep | proof of our own logic/SQL at its level
internal/common/cache/facade_test.go | delete | (3 tests) populate/L1-hit/evict-both: proven by L2HitOnL1Miss + ProofOfCache
internal/common/email/email_test.go | merge | too-long and error-classification tests -> RejectsInvalid table
internal/common/email/pseudonym_test.go | keep | proof of our own logic/SQL at its level
internal/common/errs/errs_test.go | delete | (IsDiffersFromErrorsIs) stdlib behaviour
internal/common/httpanswer/answer_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpanswer/listquery_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpanswer/problem_test.go | delete | (TestProblemType) string concatenation, no rule
internal/common/httpmw/account_ratelimit_internal_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpmw/account_ratelimit_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpmw/chain_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpmw/clientip_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpmw/correlation_test.go | merge | absent/present/malformed -> canonical-ID table (incl. echo)
internal/common/httpmw/path_secret_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpmw/querytext_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpmw/ratelimit_internal_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpmw/ratelimit_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpmw/recover_test.go | keep | proof of our own logic/SQL at its level
internal/common/httpmw/requestlog_test.go | merge | 2xx/4xx/5xx -> one table
internal/common/httpmw/route_ratelimit_test.go | delete | (one test) trusted-peer forwarding is ClientIPKeyer: proven in clientip_test.go and chain_test.go; other tests kept
internal/common/httpmw/security_headers_test.go | delete | (one test) error-response duplicate: headers are set before the handler runs; proven by SetsAllFourOnEveryResponse
internal/common/idempotency/derive_test.go | keep | proof of our own logic/SQL at its level
internal/common/idempotency/middleware_test.go | merge | FirstCall -> Replay; OverSized413 -> oversize-hook declined case; 3 build panics -> one table
internal/common/idempotency/replay_test.go | keep | proof of our own logic/SQL at its level
internal/common/idempotency/routes_test.go | keep | proof of our own logic/SQL at its level
internal/common/idempotency/store_integration_test.go | new | PostgresStore had no proof in common: runs the contract as app role; sabotage (caller scoping removed) failed it
internal/common/idempotency/store_test.go | merge | 8 InMemory tests -> one Store contract (TDL: same repository tests for every implementation); compile-time asserts dropped (NewPostgresStore/contract call already type-check)
internal/common/jobs/dead_letter_replay_test.go | keep | proof of our own logic/SQL at its level
internal/common/jobs/jobs_integration_test.go | keep | proof of our own logic/SQL at its level
internal/common/jobs/telemetry_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/actor_metadata_test.go | merge | saga retry-budget test moved to saga_stall_test.go; actor metadata rules kept
internal/common/messaging/attempt_timeout_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/audit_actor_integration_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/dead_letter_gauges_explain_integration_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/dead_letter_gauges_integration_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/dead_letter_gauges_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/dead_letter_replay_integration_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/dlq_metrics_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/errors_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/eventprocessor_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/export_test.go | keep | test hooks, no tests
internal/common/messaging/fixture_integration_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/inbox_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/inbox_unit_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/marshaler_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/outbox_forwarder_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/pubsub_integration_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/replay_now_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/router_test.go | merge | two act-field tests -> one (TestAuditMiddleware_RecordsTheImpersonationTheMessageCarries); HandlerError test deleted: inbox-clean-on-failure proven in TestRouter_PermanentFailure_DeadLetters, failed audit row in audit_actor_integration_test.go TestAuditMiddleware_FailureStoresAStableCodeNotTheRawError
internal/common/messaging/saga_stall_gauge_test.go | keep | proof of our own logic/SQL at its level
internal/common/messaging/saga_stall_test.go | keep | our stall threshold rules; received the retry-budget test
internal/common/objectstore/s3_integration_test.go | keep | proof of our own logic/SQL at its level
internal/common/obs/health_test.go | keep | proof of our own logic/SQL at its level
internal/common/obs/otel_test.go | keep | proof of our own logic/SQL at its level
internal/common/obs/slog_test.go | keep | proof of our own logic/SQL at its level
internal/common/openapi/openapi_test.go | keep | proof of our own logic/SQL at its level
internal/common/realtime/pusher_test.go | delete | tests of a no-op and a test fake: glue
internal/common/amountwords/amountwords_test.go | keep | unit proof of our own logic
internal/common/bulkimport/chunk_test.go | keep | unit proof of our own logic
internal/common/bulkimport/claims_test.go | keep | unit proof of our own logic
internal/common/bulkimport/contract_test.go | keep | unit proof of our own logic
internal/common/bulkimport/facts_test.go | keep | unit proof of our own logic
internal/common/bulkimport/held_test.go | keep | unit proof of our own logic
internal/common/bulkimport/hold_test.go | keep | unit proof of our own logic
internal/common/bulkimport/landing_test.go | keep | unit proof of our own logic
internal/common/bulkimport/opening_entry_test.go | keep | unit proof of our own logic
internal/common/bulkimport/origin_test.go | keep | unit proof of our own logic
internal/common/bulkimport/parse_test.go | keep | unit proof of our own logic
internal/common/bulkimport/start_test.go | keep | unit proof of our own logic
internal/common/bulkimport/taken_test.go | keep | dropped constant-equals-constant test (MaxAssumeTaken = MaxRows)
internal/common/bulkimport/triage_test.go | keep | unit proof of our own logic
internal/common/bulkimport/verdicts_test.go | keep | unit proof of our own logic
internal/common/bulkimporthttp/answer_test.go | keep | unit proof of our own logic
internal/common/bulkimporthttp/command_id_test.go | keep | unit proof of our own logic
internal/common/bulkimporthttp/decode_test.go | keep | unit proof of our own logic
internal/common/bulkimporthttp/handler_test.go | keep | unit proof of our own logic
internal/common/bulkimporthttp/landing_test.go | keep | unit proof of our own logic
internal/common/bulkimporthttp/limit_test.go | keep | unit proof of our own logic
internal/common/bulkimporthttp/retry_test.go | keep | dropped constructor nil-guard panic test (wiring glue)
internal/common/bulktransfer/bulktransfer_test.go | keep | now also proves non-adjacent dedupe keeps order
internal/common/bulktransfer/request_test.go | merge | non-adjacent dedupe/order moved into TestPick_NamedIDsAreDeduplicatedAndBounded
internal/common/commercepolicy/advance_test.go | keep | unit proof of our own logic
internal/common/commercepolicy/approvals_test.go | keep | unit proof of our own logic
internal/common/commercepolicy/docseries_test.go | keep | unit proof of our own logic
internal/common/commercepolicy/gstrate_test.go | keep | unit proof of our own logic
internal/common/commercepolicy/policy_test.go | keep | unit proof of our own logic
internal/common/commercepolicy/purchase_test.go | keep | unit proof of our own logic
internal/common/commercepolicy/review_test.go | keep | unit proof of our own logic
internal/common/commercepolicy/scheduleclass_test.go | keep | unit proof of our own logic
internal/common/completeness/completeness_test.go | merge | dropped GapTable and empty-list tests; both proven by TestGapOf_EveryRowOfTheTable (DeepEqual on non-nil empty slice)
internal/common/completeness/fill_author_test.go | keep | unit proof of our own logic
internal/common/completenesshttp/already_set_test.go | keep | unit proof of our own logic
internal/common/completenesshttp/problem_test.go | keep | unit proof of our own logic
internal/common/csvsafe/csvsafe_test.go | keep | unit proof of our own logic
internal/common/druglicence/druglicence_test.go | keep | unit proof of our own logic
internal/common/druglicence/forms_test.go | keep | unit proof of our own logic
internal/common/drugschedule/drugschedule_test.go | keep | unit proof of our own logic
internal/common/expiry/expiry_test.go | keep | unit proof of our own logic
internal/common/faketest/faketest_test.go | keep | unit proof of our own logic
internal/common/fieldcheck/fieldcheck_test.go | keep | unit proof of our own logic
internal/common/gst/gst_test.go | keep | unit proof of our own logic
internal/common/gststate/gststate_test.go | keep | unit proof of our own logic
internal/common/gsttax/gsttax_test.go | keep | unit proof of our own logic
internal/common/humantext/humantext_test.go | keep | unit proof of our own logic
internal/common/ids/canonical_test.go | keep | unit proof of our own logic
internal/common/ids/distinct_test.go | keep | unit proof of our own logic
internal/common/ids/ids_test.go | keep | trimmed: TimeOrdered/Unique/ConcurrentSafe were google/uuid behaviour; v7-version check stays
internal/common/lifecycle/lifecycle_test.go | keep | unit proof of our own logic
internal/common/listquery/filters_test.go | keep | unit proof of our own logic
internal/common/listquery/param_test.go | keep | unit proof of our own logic
internal/common/listquery/readers_test.go | keep | unit proof of our own logic
internal/common/listquery/seal_test.go | keep | unit proof of our own logic
internal/common/listquery/search_test.go | keep | unit proof of our own logic
internal/common/listquery/sort_test.go | keep | unit proof of our own logic
internal/common/listquery/spec_test.go | keep | unit proof of our own logic
internal/common/listsqlgen/count_test.go | keep | unit proof of our own logic
internal/common/listsqlgen/listsqlgen_test.go | keep | unit proof of our own logic
internal/common/listsqlgen/walk_test.go | keep | unit proof of our own logic
internal/common/money/money_test.go | keep | dropped FormatPaiseINR shorthand test (one-line forwarder, glue)
internal/common/pagination/bind_filter_test.go | keep | unit proof of our own logic
internal/common/pagination/bindtest/bindtest_test.go | keep | unit proof of our own logic
internal/common/pagination/cursor_v2_test.go | keep | unit proof of our own logic
internal/common/pagination/export_test.go | keep | unit proof of our own logic
internal/common/pagination/pagination_test.go | merge | dropped RoundTrip (BuildPage_FullPageDetectsMore, cursor_v2 RoundTripsEachKind), EncodeEmpty (cursor_v2 WritesVersionTwo), DecodeEmpty (TestDecodeSequence, DecodeFor_EmptyIsTheFirstPage); TestParsePageSize kept
internal/common/pagination/seal_test.go | merge | dropped RefusesACursorOfAnotherSort; same as cursor_v2 TestDecodeFor_RefusesAnotherSortsCursor
internal/common/pagination/walk_test.go | keep | unit proof of our own logic
internal/common/pan/pan_test.go | keep | unit proof of our own logic
internal/common/parcel/parcel_test.go | keep | unit proof of our own logic
internal/common/phone/phone_test.go | keep | unit proof of our own logic
internal/common/postaladdress/postaladdress_test.go | keep | unit proof of our own logic
internal/common/refdata/pincode/pincode_test.go | keep | unit proof of our own logic
internal/common/reportperiod/period_test.go | keep | unit proof of our own logic
internal/common/settlement/apply_test.go | keep | unit proof of our own logic
internal/common/settlement/fingerprint_test.go | keep | unit proof of our own logic
internal/common/settlement/import_test.go | keep | unit proof of our own logic
internal/common/settlement/propose_test.go | keep | unit proof of our own logic
internal/common/settlement/settlement_test.go | keep | unit proof of our own logic
internal/common/slug/slug_test.go | keep | unit proof of our own logic
internal/common/tablehttp/book_bench_test.go | keep | unit proof of our own logic
internal/common/tablehttp/column_test.go | keep | unit proof of our own logic
internal/common/tablehttp/export_test.go | keep | unit proof of our own logic
internal/common/tablehttp/refusal_test.go | keep | unit proof of our own logic
internal/common/tablehttp/report_test.go | keep | unit proof of our own logic
internal/common/textlimit/reason_test.go | keep | unit proof of our own logic
internal/common/textlimit/textlimit_test.go | keep | unit proof of our own logic
