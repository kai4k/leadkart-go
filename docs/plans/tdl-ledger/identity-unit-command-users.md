# Identity: app/command tests, "command-users" slice

path (under internal/identity) | verdict | reason | proven now

- app/command/permission_request_oldest_integration_test.go | move | database test | adapters/permission_request_decidable_agreement_integration_test.go
- app/command/joining_one_connection_integration_test.go | move | database test | adapters/register_returning_owner_one_connection_integration_test.go
- app/command/import_members_integration_test.go | move | database test | adapters/import_members_chunk_integration_test.go
- app/command/admin_password_reset_test.go | keep | each command applies the default password policy | same
- app/command/authority_reads_test.go | delete | compile assertion and constructor nil panic | wiring compiles; adapters/permission_request_decidable_agreement_integration_test.go passes AuthorityReads
- app/command/drug_licences_test.go | delete | handlers are glue; rules are domain and SQL | domain/companylicence/licence{,_version}_test.go; adapters/company_licence_repository_integration_test.go (limit sabotage-checked); companysettings/ports/drug_licences_integration_test.go
- app/command/export_test.go | keep | test exports, shared with sibling | -
- app/command/fakes_test.go, helpers_test.go | keep | shared helpers | -
- app/command/handover_retry_test.go | keep | orchestration: retry rows, sent events, rank refusal | same
- app/command/handover_test.go | keep | orchestration and eligibility rules | same
- app/command/import_members_order_test.go | keep | pure ordering rule | same
| app/command/impersonation_test.go | keep, trimmed | orchestration: event written in the same tx, ambiguous commit, idempotent end; removed constructor panics, wrapped-error and duplicate end tests | same file (TestEndImpersonationSession_WritesTheEndEventOrFails proves delete + idempotent not-found) |
| app/command/import_members_test.go | keep | import orchestration, row rules, authority before read, hidden suspended persons | same file |
| app/command/joining_credentials_test.go | keep | credential, lock order, staff e-mail security | same file |
| app/command/permission_request_access_test.go | keep | approver queue authority and read cost | same file |
| app/command/permission_request_test.go | keep, trimmed | request/cancel rules and lock; removed two error-wrapping tests | same file |
| app/command/person_change_guard_test.go | keep | last-owner protection, restart on concurrent change | same file |
| app/command/person_platform_test.go | delete | glue over the person aggregate; testNow moved to helpers_test.go | domain/person (TestGloballySuspend_*, TestLiftGlobalSuspension_*, TestUpdateProfile_*); guard in person_change_guard_test.go |
| app/command/register_tenant_test.go | keep, trimmed | joining orchestration, post-commit role assignment; removed propagation and constructor-panic tests | same file; domain/tenant |
| app/command/reporting_history_test.go | keep | audit rows written by the handler | same file |
| app/command/saved_views_test.go | keep | payload whitelist and locked save | same file |
| app/command/save_preferences_test.go | keep | concurrent save, invalid writes nothing | same file |
| app/command/tenant_updates_test.go | keep, trimmed | only the platform-tenant guard (and its fail-closed error) is a handler rule | domain/tenant (TestUpdateProfile_*, TestNewStatutory_*, TestUpdateSettings_*, TestSuspend_*, TestActivate_*); common/gst |
| app/command/transfer_reports_test.go | keep | bulk reassignment orchestration and authority | same file |
| app/command/user_activation_test.go | keep | temporary passwords, takeover, impersonation, rollback | same file |
| app/command/user_authz_test.go | keep, trimmed | authority, stale form, session rules; removed zero-id input table | same file; domain/membership (TestAssignManager_RejectsSelfReference) |
| app/command/user_create_test.go | keep, trimmed | password policy, who may add users, e-mail disclosure; removed constructor-panic and error-wrapping tests | same file |
| app/command/user_management_test.go | keep, trimmed | login ending, last owner, reset budget; removed input, nil-repo, not-found and forwarding tests | same file; domain/person (TestUpdateProfile_*) |
| app/command/role_management_test.go | keep | role policy, tenant lock, token rotation | same file |
| app/command/authority_support_test.go | keep, trimmed | shared helpers; unused ones removed | compile + lint |
| app/command/fixture_integration_test.go | delete | no integration test left in app/command | adapters fixtures |
| domain/companylicence/licence_test.go | merge | stale-version rule added (replaces the handler-level drug_licences test) | same file |
| adapters/company_licence_repository_pg_integration_test.go | keep (new) | SQL: unique number, limit, tenant scope | same file |
