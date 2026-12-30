# TDL ledger: identity

Verdicts: keep / move / merge / delete. "Added" files hold the proof a deleted file lost.
Sections below were written per slice; paths are relative as each section says.

## service/ and files no slice owned

path | verdict | reason | where proven now
--- | --- | --- | ---
internal/identity/service/component_test.go | added | ADR 0062 component level: main journeys over real routes and subscribers | itself
internal/identity/ports/main_test.go | keep (changed) | goroutine-leak gate for the unit package; database set-up removed | itself
internal/identity/ports/runtests_integration_test.go | delete | database test-main plumbing; ports has no database tests | none needed
internal/identity/ports/testmain_runtests_test.go | delete | build-tag twin of the above | none needed
internal/identity/adapters/backlog_probe_integration_test.go | added | SQL of the outbox backlog probe | itself
internal/identity/adapters/email_change_race_integration_test.go | added | concurrent email change, lock SQL | itself
internal/identity/adapters/members_sort_paging_integration_test.go | added | member list sort and paging SQL | itself
internal/identity/adapters/row_lock_integration_test.go | added | row-lock SQL | itself

## identity: adapters

path | keep/move/merge/delete | reason | where proven now
--- | --- | --- | ---
internal/identity/adapters/actor_directory_integration_test.go | keep | directory SQL: tenant boundary of names | same file
internal/identity/adapters/audit_feed_explain_integration_test.go | keep | index plan gate | same file
internal/identity/adapters/audit_module_records_integration_test.go | keep | filter SQL | same file
internal/identity/adapters/audit_tenant_filter_integration_test.go | keep | tenant isolation and index plan | same file
internal/identity/adapters/auditsqlgen/auditsqlgen_test.go | keep | generated SQL drift gate | same file
internal/identity/adapters/auth_router_integration_test.go | keep | cross-tenant sign-in read SQL | same file
internal/identity/adapters/authority_lock_pg_integration_test.go | keep | lock race and transaction requirement | same file
internal/identity/adapters/authority_lock_pg_test.go | keep | inline SQL matches sqlc query | same file
internal/identity/adapters/captcha_used_test.go | keep | own replay logic (Redis down, capacity), not a thin wrapper | same file
internal/identity/adapters/company_directory_integration_test.go | keep | cross-company read SQL | same file
internal/identity/adapters/company_names_explain_integration_test.go | keep | index plan gate | same file
internal/identity/adapters/device_counts_integration_test.go | merge | cases share one database (TestDeviceCounts); SQL counter, races | same file
internal/identity/adapters/device_trust_integration_test.go | merge | cases share one database (TestDeviceTrust); round trip, purge, indexes | same file
internal/identity/adapters/directory_search_explain_integration_test.go | keep | tenant-bounded plan gate | same file
internal/identity/adapters/email_change_request_explain_integration_test.go | keep | index plan gate | same file
internal/identity/adapters/email_change_request_repository_pg_test.go | merge | cases share one database; constraints, isolation, order | same file
internal/identity/adapters/export_integration_test.go | keep | test support (exports), no tests | same file
internal/identity/adapters/export_test.go | keep | test support (exports), no tests | same file
internal/identity/adapters/fixture_integration_test.go | keep | shared fixture, no tests | same file
internal/identity/adapters/mfa_stamp_eviction_test.go | keep | own eviction logic | same file
internal/identity/adapters/identity_home_figures_integration_test.go | keep | read SQL and index use | same file
internal/identity/adapters/identity_readers_integration_test.go | keep | readers under RLS; now also proves MemberStatus tenant boundary | same file
internal/identity/adapters/impersonation_sessions_explain_integration_test.go | keep | index plan gate | same file
internal/identity/adapters/impersonation_store_pg_integration_test.go | merge | cases share one database; store contract | same file
internal/identity/adapters/import_lock_integration_test.go | keep | row lock race | same file
internal/identity/adapters/import_reads_integration_test.go | merge | cases share one database; statement counts, depth cap | same file
internal/identity/adapters/import_writes_integration_test.go | merge | cases share one database; batch writes, constraints | same file
internal/identity/adapters/inactive_roles_sql_integration_test.go | keep | role filtering inside SQL | same file
internal/identity/adapters/keyset_explain_integration_test.go | keep | index plan gate under RLS | same file
internal/identity/adapters/lockout_atomic_integration_test.go | merge | cases share one database, purge first; duplicate parity test deleted (TestLockout_SQLMatchesTheAggregatePolicy) | same file
internal/identity/adapters/login_repository_pg_test.go | merge | cases share one database; password write round trips | same file
internal/identity/adapters/member_handover_latest_integration_test.go | keep | read SQL and index plans | same file
internal/identity/adapters/member_handover_pg_integration_test.go | keep | round trip, once-only write, isolation | same file
internal/identity/adapters/member_handover_results_race_integration_test.go | keep | race | same file
internal/identity/adapters/member_ids_explain_integration_test.go | keep | index plan gate | same file
internal/identity/adapters/member_mobile_integration_test.go | merge | cases share one database; unique index, check constraint | same file
internal/identity/adapters/member_names_integration_test.go | keep | status derived in SQL | same file
internal/identity/adapters/member_search_integration_test.go | merge | cases share one database; search SQL | same file
internal/identity/adapters/member_search_within_integration_test.go | keep | search bound in SQL | same file
internal/identity/adapters/member_statuses_integration_test.go | delete | status rule is unit-level: member_and_approver_facts_pg_test.go; tenant boundary: identity_readers_integration_test.go | member_and_approver_facts_pg_test.go, identity_readers_integration_test.go
internal/identity/adapters/members_filtered_integration_test.go | merge | cases share one database; filter SQL (ManagerLeft overlaps reporting tree, kept) | same file
internal/identity/adapters/membership_repository_pg_test.go | merge | cases share one database; round trip, constraints, isolation | same file
internal/identity/adapters/membership_status_check_integration_test.go | keep | migration constraint | same file
internal/identity/adapters/mfa_challenge_strikes_pg_test.go | keep | outbox fixture helpers, no tests | same file
internal/identity/adapters/mfa_code_counts_pg_integration_test.go | merge | cases share one database; counter contract and race | same file
internal/identity/adapters/mfa_explain_integration_test.go | keep | index plan gate | same file
internal/identity/adapters/mfa_repository_pg_integration_test.go | merge | cases share one database; cross-instance races and unique factors | same file
internal/identity/adapters/mfa_secret_box_test.go | keep | key rotation, binding and redaction: security logic | same file
internal/identity/adapters/passwordpolicy_offline_list_test.go | keep | own matching rules | same file
internal/identity/adapters/permission_request_oldest_integration_test.go | keep | index use | same file
internal/identity/adapters/permission_request_repository_pg_test.go | merge | cases share one database; keyset, row serialisation | same file
internal/identity/adapters/permission_request_scope_integration_test.go | keep | tenant boundary and cursor binding | same file
internal/identity/adapters/permission_requests_sorts_explain_integration_test.go | keep | index plan gate | same file
internal/identity/adapters/permreqsqlgen/permreqsqlgen_test.go | keep | generated SQL drift gate | same file
internal/identity/adapters/person_guard_one_connection_integration_test.go | keep | one-connection transaction proofs; duplicate saturation test deleted | same file
internal/identity/adapters/person_repository_pg_test.go | merge | cases share one database; outbox, unique email, round trip | same file
internal/identity/adapters/preference_pg_integration_test.go | merge | cases share one database; round trip, check constraints | same file
internal/identity/adapters/read_joins_tx_integration_test.go | keep | reads join the caller transaction | same file
internal/identity/adapters/refresh_token_repository_pg_test.go | merge | cases share one database; same-transaction writes | same file
internal/identity/adapters/registered_integration_test.go | keep | event drain on write | same file
internal/identity/adapters/reporting_history_pg_integration_test.go | keep | isolation and transaction join | same file
internal/identity/adapters/reporting_tree_pg_integration_test.go | merge | cases share one database; recursive SQL | same file
internal/identity/adapters/role_hierarchy_edges_pg_test.go | merge | cases share one database; constraints, cycle, recursion | same file
internal/identity/adapters/role_holders_integration_test.go | keep | index use and SQL counts | same file
internal/identity/adapters/role_repository_pg_test.go | merge | cases share one database; JSONB, unique name, RLS | same file
internal/identity/adapters/refresh_family_revoke_writes_integration_test.go | keep | no token write on revoke; evict after commit | same file
internal/identity/adapters/saved_views_integration_test.go | merge | cases share one database; authority rule to app/command/saved_views_test.go, visibility to domain/savedview/view_test.go | same file
internal/identity/adapters/security_stamp_cache_test.go | keep | own cache and invalidation logic | same file
internal/identity/adapters/replica_owner_connection_integration_test.go | keep | seed helpers, no tests | same file
internal/identity/adapters/stamps_integration_test.go | keep | shared stamp factory, no tests | same file
internal/identity/adapters/tenant_outbox_integration_test.go | merge | duplicate exactly-once test folded into the envelope test | same file
internal/identity/adapters/tenant_repository_pg_test.go | keep | outbox and unique slug; duplicate Add-outbox test deleted (tenant_outbox_integration_test.go) | same file
internal/identity/adapters/tenants_page_explain_integration_test.go | keep | index plan gate | same file

## identity: domain, identitytest, integrationevents (unit)

51 files / 532 Test funcs before; 50 / 530 after.

path | keep/move/merge/delete | reason | where proven now
---|---|---|---
internal/identity/domain/authority/actor_test.go | keep | domain rule table tests for authority | here (domain unit)
internal/identity/domain/authority/admin_tier_test.go | keep | domain rule table tests for authority | here (domain unit)
internal/identity/domain/authority/credentials_test.go | keep | domain rule table tests for authority | here (domain unit)
internal/identity/domain/authority/errors_test.go | keep | domain rule table tests for authority | here (domain unit)
internal/identity/domain/authority/export_test.go | keep | test export helper, no tests | n/a
internal/identity/domain/authority/member_test.go | keep | domain rule table tests for authority | here (domain unit)
internal/identity/domain/authority/mobile_test.go | keep | domain rule table tests for authority | here (domain unit)
internal/identity/domain/authority/policy_test.go | keep | domain rule table tests for authority; TestAdminMustHold_PurchaseAndWallet deleted (checked only the test helper list) | TestApproval_AdminMustHoldAuthorityAndMoney, same file
internal/identity/domain/authority/rank_test.go | keep | domain rule table tests for authority | here (domain unit)
internal/identity/domain/companylicence/licence_test.go | keep | domain rule table tests for companylicence | here (domain unit)
internal/identity/domain/emailchange/approvers_test.go | keep | domain rule table tests for emailchange | here (domain unit)
internal/identity/domain/emailchange/request_test.go | keep | domain rule table tests for emailchange | here (domain unit)
internal/identity/domain/impersonation/session_test.go | keep | domain rule table tests for impersonation | here (domain unit)
internal/identity/domain/login/lockout_test.go | keep | domain rule table tests for login | here (domain unit)
internal/identity/domain/login/login_test.go | keep | domain rule table tests for login | here (domain unit)
internal/identity/domain/login/refusal_test.go | keep | domain rule table tests for login | here (domain unit)
internal/identity/domain/membership/employment_test.go | keep | domain rule table tests for membership | here (domain unit)
internal/identity/domain/membership/imported_test.go | keep | domain rule table tests for membership | here (domain unit)
internal/identity/domain/membership/membership_test.go | keep | domain rule table tests for membership | here (domain unit)
internal/identity/domain/membership/membershiptest/fake_repository_test.go | keep | only proof the fake honours commit/rollback | here
internal/identity/domain/membership/mobile_test.go | keep | domain rule table tests for membership | here (domain unit)
internal/identity/domain/membership/status_test.go | keep | domain rule table tests for membership | here (domain unit)
internal/identity/domain/mfa/code_lock_test.go | keep | domain rule table tests for mfa | here (domain unit)
internal/identity/domain/mfa/factor_test.go | keep | domain rule table tests for mfa | here (domain unit)
internal/identity/domain/mfa/recovery_test.go | keep | domain rule table tests for mfa | here (domain unit)
internal/identity/domain/passwordpolicy/password_base_words_test.go | keep | domain rule table tests for passwordpolicy | here (domain unit)
internal/identity/domain/permissionrequest/request_test.go | keep | domain rule table tests for permissionrequest | here (domain unit)
internal/identity/domain/person/bounded_password_test.go | keep | domain rule table tests for person | here (domain unit)
internal/identity/domain/person/credential_test.go | keep | domain rule table tests for person | here (domain unit)
internal/identity/domain/person/person_test.go | keep | domain rule table tests for person | here (domain unit)
internal/identity/domain/person/session_test.go | keep | domain rule table tests for person | here (domain unit)
internal/identity/domain/preference/preference_test.go | keep | domain rule table tests for preference | here (domain unit)
internal/identity/domain/refreshtoken/family_test.go | keep | domain rule table tests for refreshtoken | here (domain unit)
internal/identity/domain/refreshtoken/refreshtokentest/fake_repository_test.go | keep | only proof the fake honours commit/rollback | here
internal/identity/domain/role/role_test.go | keep | domain rule table tests for role | here (domain unit)
internal/identity/domain/rolehierarchy/edge_test.go | keep | domain rule table tests for rolehierarchy | here (domain unit)
internal/identity/domain/rolehierarchy/rolehierarchytest/fake_repository_test.go | keep | only proof the fake honours commit/rollback | here
internal/identity/domain/savedview/view_test.go | keep | domain rule table tests for savedview | here (domain unit)
internal/identity/domain/signin/signin_test.go | keep | domain rule table tests for signin | here (domain unit)
internal/identity/domain/signin/deactivated_candidates_test.go | keep | domain rule table tests for signin | here (domain unit)
internal/identity/domain/tenant/missing_fields_test.go | keep | domain rule table tests for tenant | here (domain unit)
internal/identity/domain/tenant/settings_test.go | keep | domain rule table tests for tenant | here (domain unit)
internal/identity/domain/tenant/status_test.go | keep | domain rule table tests for tenant | here (domain unit)
internal/identity/domain/tenant/tenant_test.go | keep | domain rule table tests for tenant | here (domain unit)
internal/identity/identitytest/impersonation_store_test.go | keep | contract of the in-memory fake | here; same contract on Postgres in adapters/impersonation_store_pg_integration_test.go
internal/identity/identitytest/mfa_repository_test.go | keep | contract of the in-memory fake | here; same contract on Postgres in adapters/mfa_repository_pg_integration_test.go
internal/identity/integrationevents/arch_test.go | keep | architecture rules for the published events | here
internal/identity/integrationevents/mapping_test.go | keep | domain to integration event mapping | here
internal/identity/integrationevents/readbytes_test.go | keep | helper used by arch_test | here
internal/identity/integrationevents/wire_test.go | keep | wire shape: zero actor/tenant omitted | here
internal/identity/domain/passwordpolicy/checker_test.go | delete | glue: Noop returns false,nil; its only other line a compile check | app/command tests and adapters pass passwordpolicy.Noop{} as Checker; password_base_words_test.go keeps the package tested

## TDL ledger: identity unit, app (except command)

path | verdict | reason | proven where
---|---|---|---
internal/identity/app/query/active_holders_of_test.go | delete | forwarding query; only asserted a zero-input guard | none needed
internal/identity/app/query/ancestors_test.go | delete | forwarding query; only asserted a zero-input guard | none needed
internal/identity/app/query/is_current_member_test.go | delete | forwarding query; only asserted a zero-input guard | none needed
internal/identity/app/query/ranked_holders_test.go | delete | forwarding query; only asserted a zero-input guard | none needed
internal/identity/app/query/audit_test.go | keep (trimmed) | operator hiding, one-lookup naming, cursor binding, filters; guard/projection/panic tests cut | itself
internal/identity/app/query/authority_from_test.go | keep | claims to authority security rules | itself
internal/identity/app/query/capabilities_test.go | keep (trimmed) | active-company switch list and stamp-keyed cache; assigned role and super-admin flag reach the view; error/panic tests cut | itself
internal/identity/app/query/company_choices_test.go | keep | sign-in company choice security rules | itself
internal/identity/app/query/company_gaps_test.go | keep | licence gap follows valid licences | itself
internal/identity/app/query/company_gst_test.go | keep | GSTIN state code; shared fixture | itself
internal/identity/app/query/company_names_test.go | keep | one name lookup per page | itself
internal/identity/app/query/company_profile_test.go | delete | projection of a read | state code: company_gst_test.go
internal/identity/app/query/decidable_email_change_requests_test.go | keep | caller without authority reads nothing | itself
internal/identity/app/query/drug_licences_test.go | keep (trimmed) | licence status on IST business day; unused helper removed | itself
internal/identity/app/query/email_change_approvers_test.go | keep | who decides an email change | itself
internal/identity/app/query/email_change_request_test.go | keep (trimmed) | unknown approver refused; not-found/zero-input tests cut | itself
internal/identity/app/query/handover_test.go | keep | handover refusals and 15 minute bound | itself
internal/identity/app/query/order_request_parsing_test.go | delete | helpers only served deleted guard and panic tests | -
internal/identity/app/query/impersonation_test.go | rewritten | list projection and guards are glue; the company name per session is asserted | itself
internal/identity/app/query/is_active_member_test.go | keep | only active status counts | itself
internal/identity/app/query/may_work_test.go | keep | permission rule | itself
internal/identity/app/query/member_names_test.go | keep | bounds and tenant scope | itself
internal/identity/app/query/member_search_test.go | keep (trimmed) | reach scope rule and shared fixtures; unused helpers removed | itself
internal/identity/app/query/mfa_status_test.go | keep | when a second factor is required | itself
internal/identity/app/query/oldest_decidable_permission_requests_test.go | keep | no authority, no requests | itself
internal/identity/app/query/owner_directory_test.go | keep | ownership rule | itself
internal/identity/app/query/password_policy_test.go | keep | default policy fallback; other errors surface | itself
internal/identity/app/query/permission_request_test.go | delete | forwarding reads: guards, projection, panics | none needed
internal/identity/app/query/platform_stats_test.go | keep (trimmed) | delta window closed set and caching; panic test cut | itself
internal/identity/app/query/platform_test.go | delete | person reads: guards, projection, error passthrough | none needed
internal/identity/app/query/preferences_test.go | keep | defaults, own row only | itself
internal/identity/app/query/reporting_history_test.go | keep | support actor stays anonymous | itself
internal/identity/app/query/role_holders_test.go | delete | forwarding count | none needed
internal/identity/app/query/roles_test.go | keep (rewritten) | glue tests deleted; now only the status filter and counts (ADR 0073) | itself
internal/identity/app/query/saved_views_test.go | keep | visibility rule | itself
internal/identity/app/query/search_test.go | keep (trimmed) | clamps, partial result, caching; panic test cut | itself
internal/identity/app/query/sessions_test.go | keep (trimmed) | only own session marked current; the rest was glue | itself
internal/identity/app/query/signed_in_elsewhere_recipients_test.go | keep | recipient rule | itself
internal/identity/app/query/target_people_test.go | keep | target rank | itself
internal/identity/app/query/tenant_test.go | keep (rewritten) | projection test deleted; now only the default password policy of a company with none stored | itself
internal/identity/app/query/tenants_page_test.go | keep | platform company on first page only | itself
internal/identity/app/query/users_test.go | keep (trimmed) | override visibility rule and default-active filter; reads and fake-repo filter tests cut | itself; filter/count SQL: adapters/members_filtered_integration_test.go
internal/identity/app/arch_test.go | keep | architecture gate | itself
internal/identity/app/required_dependency_arch_test.go | keep | architecture gate | itself
internal/identity/app/argon2/argon2_test.go | keep | password hashing | itself
internal/identity/app/argon2/gate_test.go | keep | concurrency gate | itself
internal/identity/app/jobs/login_phantom_purge_test.go | keep | batching and cap orchestration | itself
internal/identity/app/jwt/device_token_test.go | keep | token security | itself
internal/identity/app/jwt/jwt_test.go | keep | token security | itself
internal/identity/app/jwt/mfa_challenge_test.go | keep | token security | itself
internal/identity/app/permissions/resolver_test.go | keep (fakes replaced) | effective permission resolution; now on membershiptest/roletest | itself
internal/identity/app/refreshmint/refreshmint_test.go | keep | refresh token mint security | itself
internal/identity/app/seed/role_catalog_test.go | keep (fake replaced) | default role grant policy; now on roletest | itself

## identity unit tests: command sign-in slice

path | verdict | reason | where proven now
--- | --- | --- | ---
internal/identity/app/command/captcha_test.go | keep | security policy orchestration | unit, this file
internal/identity/app/command/change_password_test.go | keep (1 ctor-nil test deleted) | ownership, password rules, session revocation; nil-dep panic is glue | unit, this file
internal/identity/app/command/company_session_test.go | keep (comment fixed) | who may sign in or switch to which company; lockout rules | unit, this file
internal/identity/app/command/credentials_test.go | keep | who may reset or change whose credentials | unit, this file
internal/identity/app/command/device_test.go | keep | authority facts and temporary password strength | unit, this file
internal/identity/app/command/login_test.go | keep + 1 moved in | handler orchestration; gained the lost-owner-address registration retry | unit, this file
internal/identity/app/command/login_errors_test.go | keep | lock refusal shaping | unit, this file
internal/identity/app/command/logout_test.go | keep (1 ctor-nil test deleted) | idempotence and revocation; nil clock panic is glue | unit, this file
internal/identity/app/command/mfa_login_test.go | keep | second factor, known browser, attempt limits, step-up | unit, this file
internal/identity/app/command/mfa_code_attempt_test.go | keep | lock and count orchestration | unit, this file
internal/identity/app/command/mfa_redaction_test.go | keep | secrets never printed | unit, this file
internal/identity/app/command/mfa_server_reset_test.go | keep | audited server-side reset | unit, this file
internal/identity/app/command/refresh_test.go | keep (stale comments removed) | rotation, reuse detection, fail-closed refusals | unit, this file
internal/identity/app/command/revoke_session_test.go | keep (1 ctor-nil test deleted) | only your own sessions; nil-dep panic is glue | unit, this file
internal/identity/app/command/session_end_test.go | keep | what ends a session | unit, this file
internal/identity/app/command/step_up_test.go | keep | step-up rules | unit, this file
internal/identity/app/command/flow_integration_test.go | delete | register/login/refresh/logout and permission gate are wiring; three checks moved | owner-address retry: internal/identity/app/command/login_test.go; duplicate address: internal/identity/adapters/person_repository_pg_test.go; session target: internal/identity/adapters/session_locks_integration_test.go; HTTP journey: internal/identity/service/component_test.go; permission gate: internal/common/authn (TestRequirePermission_*)
internal/identity/app/command/login_concurrency_integration_test.go | delete | counter serialisation is an adapter proof | TestRegisterFailedLogins_ConcurrentAttemptsAreSerialisedOnTheRow in internal/identity/adapters/lockout_atomic_integration_test.go; parity in internal/identity/app/command/login_test.go
internal/identity/app/command/login_race_integration_test.go | delete | orchestration proven with fakes; row lock moved | login_test.go; internal/identity/adapters/session_locks_integration_test.go; lockout_atomic_integration_test.go
internal/identity/app/command/password_sessions_integration_test.go | delete | revocation rules are unit tests; serialisation moved | company_session_test.go (RevokesEveryFamily, FamilyRevokedAfterThePersonRead); revoke_session_test.go (reason kept); internal/identity/adapters/session_locks_integration_test.go
internal/identity/app/command/password_sessions_wiring_integration_test.go | delete | helper only | n/a
internal/identity/adapters/session_locks_integration_test.go | new | row locks and ambient transaction, sabotage-checked | itself

## Identity: app/command tests, "command-users" slice

path (under internal/identity) | verdict | reason | proven now

- app/command/permission_request_oldest_integration_test.go | move | database test | adapters/permission_request_decidable_agreement_integration_test.go
- app/command/joining_one_connection_integration_test.go | move | database test | adapters/register_returning_owner_one_connection_integration_test.go
- app/command/import_members_integration_test.go | move | database test | adapters/import_members_chunk_integration_test.go
- app/command/admin_password_reset_test.go | keep | each command applies the default password policy | same
- app/command/authority_reads_test.go | delete | compile assertion and constructor nil panic | wiring compiles; adapters/permission_request_decidable_agreement_integration_test.go passes AuthorityReads
| app/command/drug_licences_test.go | trimmed | the handlers' own part (version check, activation saved) stays; limit and duplicate are SQL, rules are domain | app/command/drug_licences_test.go TestDrugLicences_EditChecksTheVersionAndActivationIsSaved; domain/companylicence/licence_test.go; adapters/company_licence_repository_pg_integration_test.go (duplicate, limit counting an inactive licence) |
- app/command/export_test.go | keep | test exports, shared with sibling | -
- app/command/fakes_test.go, order_request_parsing_test.go | keep | shared helpers | -
- app/command/handover_retry_test.go | keep | orchestration: retry rows, sent events, rank refusal | same
- app/command/handover_test.go | keep | orchestration and eligibility rules | same
- app/command/import_members_order_test.go | keep | pure ordering rule | same
| app/command/impersonation_test.go | keep, trimmed | orchestration: event written in the same tx, ambiguous commit, idempotent end; removed constructor panics, wrapped-error and duplicate end tests | same file (TestEndImpersonationSession_WritesTheEndEventOrFails proves delete + idempotent not-found) |
| app/command/import_members_test.go | keep | import orchestration, row rules, authority before read, hidden suspended persons | same file |
| app/command/joining_credentials_test.go | keep | credential, lock order, staff e-mail security | same file |
| app/command/permission_request_access_test.go | keep | approver queue authority and read cost | same file |
| app/command/permission_request_test.go | keep, trimmed | request/cancel rules and lock; removed two error-wrapping tests | same file |
| app/command/person_change_guard_test.go | keep | last-owner protection, restart on concurrent change | same file |
| app/command/person_global_suspension_test.go | delete | glue over the person aggregate; testNow moved to order_request_parsing_test.go | domain/person (TestGloballySuspend_*, TestLiftGlobalSuspension_*, TestUpdateProfile_*); guard in person_change_guard_test.go |
| app/command/register_tenant_test.go | keep, trimmed | joining orchestration, post-commit role assignment; removed propagation and constructor-panic tests | same file; domain/tenant |
| app/command/reporting_history_test.go | keep | audit rows written by the handler | same file |
| app/command/saved_views_test.go | keep | payload whitelist and locked save | same file |
| app/command/save_preferences_test.go | keep | concurrent save, invalid writes nothing | same file |
| app/command/tenant_updates_test.go | keep, trimmed | only the platform-tenant guard (and its fail-closed error) is a handler rule | domain/tenant (TestUpdateProfile_*, TestNewStatutory_*, TestUpdateSettings_*, TestSuspend_*, TestActivate_*); common/gst |
| app/command/transfer_reports_test.go | keep | bulk reassignment orchestration and authority | same file |
| app/command/user_activation_test.go | keep | temporary passwords, takeover, impersonation, rollback | same file |
| app/command/user_role_assignment_test.go | keep, trimmed | authority, stale form, session rules; removed zero-id input table | same file; domain/membership (TestAssignManager_RejectsSelfReference) |
| app/command/user_create_test.go | keep, trimmed | password policy, who may add users, e-mail disclosure; removed constructor-panic and error-wrapping tests | same file |
| app/command/user_management_test.go | keep, trimmed | login ending, last owner, reset budget; removed input, nil-repo, not-found and forwarding tests | same file; domain/person (TestUpdateProfile_*) |
| app/command/role_management_test.go | keep | role policy, tenant lock, token rotation | same file |
| app/command/authority_facts_test.go | keep, trimmed | shared helpers; unused ones removed | compile + lint |
| app/command/fixture_integration_test.go | delete | no integration test left in app/command | adapters fixtures |
| domain/companylicence/licence_test.go | merge | stale-version rule added (replaces the handler-level drug_licences test) | same file |
| adapters/company_licence_repository_pg_integration_test.go | keep (new) | SQL: unique number, limit, tenant scope | same file |

## identity ledger: ports-a (authorization and permissions)

Paths in internal/identity unless prefixed common/ or architecture.

| path | action | reason | proven now |
|---|---|---|---|
| ports/authority_attacks_adduser_integration_test.go | delete | 4 DB tests: add-user rank/admin-tier rules | domain/authority/*_test (policy, rank, admin_tier); app/command/authority_support_test; authority_errors_test (status/code) |
| ports/authority_attacks_inputs_integration_test.go | delete | 4 DB tests: hostile role/permission inputs | domain/authority/*_test; app/command/user_authz_test (unknown/both-list names), app/command/authority_support_test (duplicates); errcodes_test, full_body_test |
| ports/authority_attacks_members_integration_test.go | delete | 3 DB tests: who may act on a member | domain/authority/*_test (member, rank, actor, credentials); app/command/authority_support_test |
| ports/authority_attacks_operators_integration_test.go | delete | 4 DB tests: platform operator rules | domain/authority/*_test; common/authn tenant_scope_test, scope_policy_test; common/messaging router_test (act_operator_id) |
| ports/authority_attacks_oracle_integration_test.go | delete | 3 DB tests: refusals reveal nothing | domain/authority/*_test (errors); app/command/permission_request_access_test (no oracle); authority_errors_test |
| ports/authority_attacks_races_integration_test.go | delete | 2 DB tests: concurrent authority writes | adapters authority_lock_pg tests (same-tenant writers serialise); app/command/authority_support_test (lock binding, re-read under lock); person_change_guard_test |
| ports/authority_attacks_races_requests_integration_test.go | delete | 4 DB tests: request races | approve/cancel/deactivate take the tenant authority lock: app/command/permission_request_test, permission_request_access_test; adapters authority_lock_pg tests |
| ports/authority_attacks_requests_integration_test.go | delete | 2 DB tests: request escalation | domain/authority/*_test; app/command/permission_request_test, permission_request_access_test |
| ports/authority_attacks_roles_integration_test.go | delete | 3 DB tests: role escalation | domain/authority/*_test; app/command/role_management_test |
| ports/authority_attacks_stale_integration_test.go | delete | 1 DB tests: stale actor | app/command/authority_support_test (TestAuthorityCommands_RotateTheTargetsStampOnlyWhenSomethingChanged, TestApprove_RotatesTheRequestersStamp; fresh actor re-read); app/command/role_management_test TestRoleEdits_RotateEveryActiveHolderOnce*; common/authn stamp check |
| ports/authz_integration_test.go | delete | 4 DB tests: route permission gates, self/tenant checks | architecture TestArch_BFFRouteGateTable; common/authn authorize_test |
| ports/hierarchy_round6_integration_test.go | delete | 3 DB tests: unchanged save, admin lifecycle, role edit while held | app/command/authority_support_test; domain/authority/*_test; architecture TestArch_BFFRouteGateTable |
| ports/leaver_handover_integration_test.go | delete | 1 DB tests: handover settles reports and requests | app/command/handover_test, transfer_reports_test; adapters member_handover_pg test; ports/authority_errors_test (assignee_not_eligible) |
| ports/member_picker_reach_integration_test.go | delete | 2 DB tests: picker reach | app/query/member_search_test; adapters member_search(_within) tests; picker_http_test |
| ports/membership_rank_integration_test.go | delete | 1 DB tests: commands act only down the ladder | app/command/authority_support_test; domain/authority/*_test (rank) |
| ports/mutation_dto_roles_integration_test.go | delete | 1 DB tests: write body equals GET | glue: writeRoleResult calls readRoleDto via httpanswer.Answer; common/httpanswer TestMutation |
| ports/mutation_dto_tenants_persons_integration_test.go | delete | 3 DB tests: write body equals GET | glue: handlers answer through the read path via httpanswer; common/httpanswer TestMutation |
| ports/mutation_dto_users_integration_test.go | delete | 1 DB tests: write body equals GET | glue: writeUserResult calls readUserDto via httpanswer.Answer; common/httpanswer TestMutation |
| ports/mutation_view_gate_integration_test.go | delete | 2 DB tests: writer without view gets 204 | write_answers_http_test; common/httpanswer TestMutation |
| ports/operator_exemption_integration_test.go | delete | 3 DB tests: operator/ownership exemptions | domain/authority/*_test; common/authn tenant_scope_test, scope_policy_test |
| ports/overrides_version_integration_test.go | delete | 2 DB tests: stale overrides form | app/command/user_authz_test (stale form, rank before version); domain/authority/*_test (OverridesVersion); errcodes_test |
| ports/path_tenant_header_integration_test.go | delete | 3 DB tests: path tenant vs X-Tenant-Id | common/authn tenant_scope_test, scope_policy_test; authorize_test |
| ports/people_directory_integration_test.go | delete | 2 DB tests: leaver filter, member names | app/query/users_test, member_names_test; adapters member_names_integration_test; picker_http_test (id list refusals; TestSearchAndNames_AnswerNothingButTheName); mfa_redaction_test TestListUsers_LeaverScreenFilters |
| ports/people_lifecycle_integration_test.go | delete | 1 DB tests: deactivate and move reports | app/command/user_activation_test, transfer_reports_test, handover_test ; ports/users_http_test (TestHandleTransferReports_RefusesABadBody) |
| ports/permission_request_authority_integration_test.go | delete | 3 DB tests: who decides a request | app/command/authority_support_test (TestApprove_WhoMay incl. deny under impersonation, TestApprove_ManagerNeedsApproveAndTheHeldPermission, TestApprove_CheckOrderAuthorityBeforeState, TestApprove_UnrevokeNeedsTheAuthorityToChangeOverrides, TestPermissionRequestVisibilityAndQueue); ports/permission_request_answers_http_test |
| ports/permission_request_cancel_race_integration_test.go | delete | 1 DB tests: cancel vs approve | app/command/permission_request_test (CancelPermissionRequest_TakesTheTenantAuthorityLock); adapters authority_lock_pg tests |
| ports/permission_request_escalation_integration_test.go | delete | 5 DB tests: request escalation | domain/authority/*_test; app/command/permission_request_test, permission_request_access_test |
| ports/permission_request_hidden_decider_integration_test.go | delete | 1 DB tests: decider who cannot view | common/httpanswer TestMutation (hidden); app/command/permission_request_access_test |
| ports/permission_request_history_integration_test.go | delete | 1 DB tests: requester history paging | adapters permission_request_scope_integration_test |
| ports/permission_request_round5_integration_test.go | delete | 3 DB tests: can_approve truth, expiry cap, concurrent approvals | app/command/permission_request_test, permission_request_access_test; adapters permission_request_decidable_agreement, authority_lock_pg tests; TestApprove_CheckOrderAuthorityBeforeState (authority lock taken once) |
| ports/profile_authority_integration_test.go | delete | 1 DB tests: profile edit rank gate | app/command/authority_support_test; domain/authority/*_test; UpdateUserProfile goes through authorityWriter.updateMember |
| ports/reporting_history_integration_test.go | delete | 1 DB tests: manager changes kept | app/command/reporting_history_test; app/query reporting_history_test; adapters reporting_history_pg test; TestCreateUser_Manager*; TestReportingHistory_ClearTransferAndCreateBoundTheReason |
| ports/role_authority_chain_integration_test.go | delete | 1 DB tests: request then role command chain | domain/authority/*_test; app/command/permission_request_test, permission_request_access_test; app/command/role_management_test; ports/full_replace_routes_http_test TestRoleWrites_ABodyThatNamesNothingIsRefused |
| ports/role_authority_integration_test.go | delete | 1 DB tests: role command policy | app/command/role_management_test; domain/authority/*_test; ports/full_replace_routes_http_test TestRoleWrites_ABodyThatNamesNothingIsRefused |
| ports/role_holders_integration_test.go | delete | 2 DB tests: role edits: reporting line, stale tokens | app/command/role_management_test (re-level, holders rotate); adapters role_holders, stamps tests; common/authn authn_test (stale 401) |
| ports/stale_actor_integration_test.go | delete | 6 DB tests: actor changed since token | domain/authority/*_test (NarrowedBy); app/command/authority_support_test; common/authn RequireFreshStamp tests; service/component_test.go (stale token, refresh, leaver) |
| ports/tenant_lookup_authority_integration_test.go | delete | 3 DB tests: slug lookup authority | mfa_redaction_test TestSlugLookups_DecideViaSatisfiesInTenant and TestRouteAuthz_IdentityRoutesRequirePermissions (tenants?slug) |
| ports/tenant_scope_integration_test.go | delete | 3 DB tests: operator tenant scope | common/authn tenant_scope_test, scope_policy_test |
| ports/tenant_scope_matrix_integration_test.go | delete | 5 DB tests: scope matrix | common/authn tenant_scope_test, scope_policy_test; architecture TestArch_BFFRouteGateTable (scope column); ports/search_gate_http_test TestRegisterTenant_IsOperatorOnly |
| ports/tenant_scope_policy_integration_test.go | delete | 6 DB tests: scope policy | common/authn tenant_scope_test, scope_policy_test |
| ports/tenant_scope_security_integration_test.go | delete | 5 DB tests: scope refusals | common/authn tenant_scope_test, scope_policy_test |
| ports/authority_errors_test.go | keep | ports error mapping; gained status+code table | itself |
| ports/permission_requests_list_test.go | keep | ports sort/filter grammar | itself |
| ports/picker_http_test.go | new | picker ?for= permission and reach, names id-list refusals | itself |
| ports/write_answers_http_test.go | new | writer without view gets 204, nothing read | itself |

## TDL ledger: identity/ports, part b (sign-in, sessions, recovery, impersonation)

Journeys: service/component_test.go TestComponent_* (sign-in, password change, sign-out, second factor, operator acting in a company). One-device and company choice are proven in app/command unit tests.

| path | verdict | reason | where proven now |
|---|---|---|---|
| internal/identity/ports/audit_http_test.go | keep | ports own parsing/DTO of audit queries | itself |
| internal/identity/ports/company_choice_http_test.go | keep | ports DTO shape and no-store headers | itself |
| internal/identity/ports/device_token_openapi_arch_test.go | keep | device token header contract | itself |
| internal/identity/ports/mfa_me_http_test.go | keep | device token and session parsing | itself |
| internal/identity/ports/mfa_openapi_arch_test.go | keep | MFA OpenAPI contract | itself |
| internal/identity/ports/mfa_redaction_test.go | keep | secret redaction of ports DTOs | itself |
| internal/identity/ports/account_recovery_budgets_integration_test.go | delete | database test in ports | app/command budget tests (user create, refresh, email change, admin reset, reactivate); TestPlatformResetPassword_* (operator budget) |
| internal/identity/ports/account_recovery_integration_test.go | delete | database test in ports | app/command credentials_test.go, emailchange domain; adapters email_change_race; ports credentials_http_test.go |
| internal/identity/ports/account_recovery_matrix_integration_test.go | delete | database test in ports | adapters email_change_race + ListPending + platform_stats_pg_test (Home widget count); notifications subscribers email_change_test.go; app/query email_change_approvers_test; command mfa_server_reset_test/step_up_test, TestEmailChangeRequests_AnotherCompanysPendingRequestIsRefused; temp password has no event field; ports TestSignInAnswers_AreNotStored (temporary password no-store) |
| internal/identity/ports/account_recovery_reactivation_integration_test.go | delete | database test in ports | app/command user_management_test TestReactivate*, register tenant returning-owner test |
| internal/identity/ports/account_states_integration_test.go | delete | database test in ports | transfer_reports_test (left refused, switched-off allowed), user_management_test (not left), MarkLeft tests; ports credentials_http_test.go, authority_errors_test.go |
| internal/identity/ports/audit_actor_filter_integration_test.go | delete | database test in ports | adapters audit filter tests; ports/audit_http_test.go (TestTenantAudit_ActorAndTimeFiltersOnTheWire) |
| internal/identity/ports/audit_actor_integration_test.go | delete | database test in ports | app/query audit tests |
| internal/identity/ports/audit_actor_names_integration_test.go | delete | database test in ports | app/query audit tests |
| internal/identity/ports/audit_support_integration_test.go | delete | database test in ports | app/query audit_test.go (TestListAuditEventsByTenant_HidesTheOperatorPersonIdOfImpersonatedRows and the other audit query tests) |
| internal/identity/ports/company_choice_integration_test.go | delete | database test in ports | app/command TestChooseCompany_*; adapters TestPersonRepository_UpdateByID_ConcurrentWriters (replay race); switch-off tests; ports TestCompanyChoiceRefusals (401 company_choice_expired, 422 not_offered); app/command TestChooseCompany_LocksThePersonFirst |
| internal/identity/ports/enumeration_integration_test.go | delete | database test in ports | app/command login tests; adapters TestLockoutStorage; ports TestSignInRefusals (423), TestLogin_RealAndPhantomLocksStartAtTheSameInstant* |
| internal/identity/ports/impersonation_liveness_integration_test.go | delete | database test in ports | adapters TestSecurityStampValidator_IsSessionLive/EndSession; common/authn; app/command TestEndImpersonationSession_AStoreErrorIsNeverSuccess |
| internal/identity/ports/impersonation_platform_tenant_integration_test.go | delete | database test in ports | app TestCreateImpersonationSession_RefusesThePlatformTenant |
| internal/identity/ports/impersonation_reach_integration_test.go | delete | database test in ports | common/authn impersonation_refusal_test; architecture session_policy_arch_test |
| internal/identity/ports/impersonation_scoped_token_integration_test.go | delete | database test in ports | app/command impersonation_test (downgraded token, expiry, family, tenant name); common/authn TestActorMembershipID (no creator stamp) |
| internal/identity/ports/impersonation_tenant_name_integration_test.go | delete | database test in ports | app/query impersonation_test.go; ports impersonation_wire_http_test.go (capabilities name, unknown company 404) |
| internal/identity/ports/known_device_header_integration_test.go | delete | database test in ports | ports mfa_me_http_test.go |
| internal/identity/ports/known_device_integration_test.go | delete | database test in ports | app TestKnownBrowser_*; adapters TestDeviceTrust |
| internal/identity/ports/login_attempts_left_integration_test.go | delete | database test in ports | app login/mfa tests; ports signin_refusals_http_test.go |
| internal/identity/ports/login_captcha_integration_test.go | delete | database test in ports | app TestSignInCaptcha_*; adapters TestUsedCaptchas_*; ports signin_refusals_http_test.go (captcha_required, invalid, challenges 404) |
| internal/identity/ports/login_limit_integration_test.go | delete | database test in ports | host TestPublicChain_TheProductionSignInLimit..., route_ratelimit_test; app budget tests |
| internal/identity/ports/login_parity_integration_test.go | delete | database test in ports | app login tests; argon2 gate_test; ports signin_refusals_http_test.go; common/authn idempotency_scope_test (command id ignored) |
| internal/identity/ports/mfa_hardening_integration_test.go | delete | database test in ports | app mfa tests; common/authn step-up window. no-store on the MFA and step-up answers: service/component_test.go (wantNoStore); staff MFA reset: app/command/mfa_server_reset_test.go TestMfaResetHandler_StaffNeedASuperUserWhoHasSteppedUp |
| internal/identity/ports/mfa_login_integration_test.go | delete | database test in ports | app/command mfa_login_test, TestMfaCodes_* ; ports/mfa_refusals_http_test.go (wire codes); service/component_test (enrol then sign in) |
| internal/identity/ports/mfa_step_up_integration_test.go | delete | database test in ports | common/authn TestTenantScope_StepUpWindow; app TestStepUpHandler_*, TestMeMfa*, TestMfaResetHandler_* ; ports/mfa_refusals_http_test.go (signed-in wire codes); 409 mfa_not_enrolled: ports/user_refusals_http_test.go |
| internal/identity/ports/multi_company_integration_test.go | delete | database test in ports | app TestSwitchCompany_*, TestLogin_*Company*, per-company switch-off/mark-left tests |
| internal/identity/ports/must_change_password_integration_test.go | delete | database test in ports | common/authn session_policy_test.go |
| internal/identity/ports/one_device_integration_test.go | delete | database test in ports | app TestLogin_ASignInEndsThePersonsOtherSession, TestLogin_LocksThePersonFirst and TestChooseCompany_LocksThePersonFirst (racing sign-ins), session_end_test (sign-out); adapters concurrent person writers, IsSessionLive |
| internal/identity/ports/owner_relink_integration_test.go | delete | database test in ports | crm subscribers owner_relink_test.go; adapters TestMemberMobile; app TestUpdateUserProfile_Mobile ports TestSearchAndNames_AnswerNothingButTheName (no phone in the picker), TestUserReads_MobileOnlyForTeamManagers |
| internal/identity/ports/password_policy_integration_test.go | delete | database test in ports | domain TestPasswordPolicy_*; app create/change password policy tests; query TestGetOwnPasswordPolicy_*; adapters backlog_probe; ports/password_wire_http_test TestPasswordRefusals_StatusCodeAndField, preferences_http_test TestCapabilities_CarriesTheCallersCompanyPasswordPolicy |
| internal/identity/ports/refresh_absolute_integration_test.go | delete | database test in ports | domain TestRotateWithGrace_AbsoluteLifetime; app/command TestRefresh_AbsoluteLifetime_EndsAnOtherwiseHealthySession; ports signin_refusals_http_test.go |
| internal/identity/ports/refresh_grace_client_integration_test.go | delete | database test in ports | domain family_test; app refresh_test |
| internal/identity/ports/refresh_grace_integration_test.go | delete | database test in ports | domain family_test; app refresh_test; adapters rotation/revocation serialise ; app TestRefresh_CarriesTheSecondFactorIntoTheNewToken; ports/signin_refusals_http_test.go |
| internal/identity/ports/security_stamp_invalidation_integration_test.go | delete | database test in ports | adapters IsFresh; app TestChangePassword_*; service/component_test.go (stale token, refresh) |
| internal/identity/ports/session_revoke_integration_test.go | delete | database test in ports | app revoke_session_test, sessions_test ; ports/session_revoke_http_test.go (404 session_not_found); common/authn security_stamp_test |
| internal/identity/ports/suspended_person_integration_test.go | delete | database test in ports | app login/refresh suspension tests; domain person |
| internal/identity/ports/user_activation_integration_test.go | delete | database test in ports | app activation tests ; ports/session_revoke_http_test.go (TestWriteActivationError_ABadRequestShapeIs400) |

## TDL ledger: identity ports (part c)

Path is relative to internal/identity/ports.

| File | Verdict | Reason | Proven at |
|---|---|---|---|
| dto_test.go | delete | database proofs despite the name | app/command/joining_credentials_test.go; adapters authority_lock_pg_integration_test, row_lock_integration_test; app/command/login_verify_test.go; domain TestGuardLastOwner; TestPersonChangeGuard_* |
| full_replace_bodies_integration_test.go | merge | rule is ports decoding | ports/strict_body_decode_test.go, ports/full_replace_routes_http_test.go |
| humantext_integration_test.go | delete | rule lives in domain | domain text tests (membership TestMarkLeft_NeedsAReason direction override); ports/errcodes_test.go |
| identity_contract_gaps_integration_test.go | merge | rules at unit/adapter level | app/query/users_test, member_search_test; app/command revoke_session/session_end/login/refresh tests; domain authority/membership/person/tenant tests; common/httpmw/querytext_test; ports/field_answers_http_test.go; ports/mfa_redaction_test.go; domain/permissionrequest request_test (reason counted in characters); ports credentials_http_test.go (temporary password no-store) |
| identity_view_sorts_integration_test.go | move | SQL ordering | adapters members_sort_paging, permission_request_scope integration tests; app/command/permission_request_access_test; ports/list_and_slug_answers_http_test.go |
| inactive_not_deleted_integration_test.go | merge | lifecycle rules | app/query/roles_test.go; app/command/authority_support_test; ports/authority_errors_test; domain role_test; inventory domain/app/adapters product tests |
| members_registered_notice_integration_test.go | delete | duplicate | internal/notifications/ports/subscribers/members_registered_test.go |
| name_reuse_integration_test.go | delete | constraint and app rules | inventory adapters flow test; companysettings settings_test; app role management tests |
| preferences_integration_test.go | delete | duplicate | domain preference; app TestSavePreferences_*; adapters TestPreferenceStorePG; ports/preferences_http_test TestPreferences_OnTheWire |
| register_tenant_gate_integration_test.go | move | route permission | ports/search_gate_http_test.go (TestRegisterTenant_IsOperatorOnly) |
| register_tenant_validation_integration_test.go | delete | rule lives in domain | domain text tests; ports/tenant_http_test.go TestWriteRegisterInvalid_NamesTheRequestField |
| retained_data_integration_test.go | merge | routes, sign-in parity, status set | route gates; app login tests; adapters search_tenants_status_integration_test.go |
| saved_views_integration_test.go | delete | duplicate | domain TestView_VisibleTo; app TestSavedViews_*; adapters TestSavedViewStorage; ports TestAuthorityRefusals_StatusAndCode (view codes), TestArchiveSavedView_OnlyTheTenantAdminPermissionMakesAnAdmin |
| search_categories_integration_test.go | move | gating, cache, SQL | ports/search_gate_http_test.go; app/query/search_test.go; adapters search_tenants_status_integration_test.go |
| slug_lookup_integration_test.go | move | answers are ports logic | ports/list_and_slug_answers_http_test.go; ports/mfa_redaction_test TestSlugLookups_DecideViaSatisfiesInTenant |
| subscribers/fixture_integration_test.go | delete | glue | with the next file |
| subscribers/subscribers_integration_test.go | merge | subscriber logic and SQL | ports/subscribers unit tests (revoke_families_test.go); adapters refresh_family_person_list_integration_test.go |
| team_import_integration_test.go | delete | app/adapters rules | app TestImportMembers_*; adapters TestImportReads/Writes; common/bulkimporthttp; TestImportLogSubscriber_FromIdentityEvents |
| tenant_default_policy_integration_test.go | move | read default | app/query/tenant_test.go; password_policy_test; domain policy tests; ports/field_answers_http_test.go TestCapabilities_RequiredArraysAreNeverNull, list_arrays_http_test.go TestLists_AnEmptyListIsAnArray |
| tenant_suspension_integration_test.go | delete | duplicate | app TestLogin_SuspendedTenant_* and lifecycle tests ; app refresh and family-revocation tests (user_authz_test), subscribers revoke_families_test; common/authn scope policy (inactive tenant) |
| tenant_version_integration_test.go | delete | duplicate | domain TestTenantVersion_MovesOnlyWithARealSectionChange; app/command TestUpdateTenantSections_AStaleVersionIsRefused; ports/tenant_http_test.go (current_version on the 409) |
| users_search_integration_test.go | delete | duplicate | adapters TestMembersFiltered/DirectorySearch; ports TestListUsers_LeaverScreenFilters (filter and q bounds) |
| errcodes_test.go | keep | untagged, ports' own logic or gate | itself |
| field_codes_source_arch_test.go | keep | untagged, ports' own logic or gate | itself |
| strict_body_decode_test.go | keep | untagged, ports' own logic or gate | itself |
| http_test.go | keep | untagged, ports' own logic or gate | itself |
| import_http_test.go | keep | untagged, ports' own logic or gate | itself |
| listspecs_test.go | keep | untagged, ports' own logic or gate | itself |
| me_http_test.go | keep | untagged, ports' own logic or gate | itself |
| platform_http_test.go | keep | untagged, ports' own logic or gate | itself |
| platform_tenant_test.go | keep | untagged, ports' own logic or gate | itself |
| route_registration_arch_test.go | keep | untagged, ports' own logic or gate | itself |
| scope_resolver_test.go | keep | untagged, ports' own logic or gate | itself |
| tenant_http_test.go | keep | untagged, ports' own logic or gate | itself |
| users_http_test.go | keep | untagged, ports' own logic or gate | itself |
| subscribers/handover_results_test.go | keep | untagged, ports' own logic or gate | itself |
| subscribers/invalidate_cache_test.go | keep | untagged, ports' own logic or gate | itself |
| subscribers/revoke_families_test.go | keep | untagged, ports' own logic or gate | itself |

## identity: second pass over app test bodies

Paths are under `app/`.

| path | change | reason | proven |
|---|---|---|---|
| command/authority_facts_test.go | inactive-role check fixed | the role sat at Administrator rank, so the control was refused by rank and never reached role_inactive | itself |
| command/user_role_assignment_test.go | 1 deleted | signed in a fresh fake person, not the registered admin | command/register_tenant_test.go (company Active) |
| command/user_management_test.go | 9 deleted | nil-dependency panics and duplicates | domain/membership TestMarkLeft_*, TestReactivate_OnlyFromLeft, TestUpdateProfile_*; same file |
| command/joining_credentials_test.go, role_management_test.go | 3 deleted | nil-dependency panics | glue |
| command/user_create_test.go | 3 deleted, happy path strengthened | input guards that asserted only an error; now asserts the saved person and membership | same file |
| command/login_test.go | 1 deleted, 1 strengthened | duplicate; sorted check passed on an empty claim | TestLogin_CorrectPasswordAtNineFailuresSucceedsAndResetsTheCounter |
| command/logout_test.go, refresh_test.go | 2 deleted, 1 strengthened | same lookup-miss branch as unknown hash | TestLogout_UnknownHash_IdempotentNil, TestRefresh_UnknownHash_ReturnsErrRefreshRejected |
| command/revoke_session_test.go | 1 deleted | zero-id guards asserting only an error | TestRevokeSession_CrossPerson (ownership) |
| command/mfa_login_test.go | 1 deleted | called no handler | adapters/mfa_code_counts_pg_integration_test.go EvictsTheGuardAndEndsTheCodeLock |
| command/permission_request_test.go | 2 strengthened, 1 deleted | any error passed; aggregate rule | domain/permissionrequest TestNew_RejectsShortReason |
| command/handover_test.go | 2 strengthened | any error passed; now ErrInsufficientRank | itself |
| command/save_preferences_test.go | 1 deleted, call counts replaced by stored state | domain rule | domain/preference TestPreferences_NewRequiresPerson |
| command/saved_views_test.go | 1 deleted | the uniqueness it checked was the fake's | adapters/saved_views_integration_test.go StorageHoldsOneNamePerListAndTheDefaultInItsCompany |
| query/decidable_email_change_requests_test.go, oldest_decidable_permission_requests_test.go, member_search_test.go | clock and nil-index panic checks deleted | glue | - |
| query/search_test.go | clamp tests rewritten, 2 deleted | asserted nothing; now the fake records the limit | TestSearch_LimitDefaultsAndIsCapped, TestSearch_LongQueryClampedTo100 |
| query/preferences_test.go | 1 deleted | duplicate | TestGetPreferences_NothingStoredReturnsDefaults |
| permissions/resolver_test.go | 3 deleted | nil guards; removed role inheritance | TestResolve_UnionsRolePermissions |
| argon2/argon2_test.go | 1 deleted | measured no timing | TestVerify_CorrectPassword, TestVerify_WrongPassword_ReturnsErrMismatch |
| seed/role_catalog_test.go | 2 deleted | subsets of exact-set tests | TestDefaultRoleCatalog_TierLevels, _ReportAndExportGrants |

## identity: gaps closed after the restructure

Paths are under internal/identity/ unless they say otherwise.

| behaviour | where proven now |
|---|---|
| 1 pending email-change count | app/command/credentials_test.go TestEmailChangeRequests_CompanyWorkflow (the decidable queue holds exactly the pending one); adapters/platform_stats_pg_test.go TestPlatformStats_CountsOnlyPendingStaffEmailChangeRequests; internal/home/app/query/approval_queue_test.go |
| 2 picker and relink | the old test proved the picker never shows a phone: ports/picker_http_test.go TestSearchAndNames_AnswerNothingButTheName, ports/errcodes_test.go TestUserReads_MobileOnlyForTeamManagers |
| 3 user_already_member, mfa_not_enrolled, no-store | ports/user_refusals_http_test.go (new) |
| 4 UpdatePersonProfile, LiftPersonGlobalSuspension | app/command/person_global_suspension_test.go (new) |
| 5 team import chunk under 3s | no timing test: wall clock would be flaky; adapters/import_members_chunk_integration_test.go importBoundedStatements stays |
| 6 company token on platform routes | ports/platform_refusals_http_test.go (new); common/authn/platform_gate_test.go, tenant_scope_test.go |
| 7 empty tenants and sessions lists | ports/list_arrays_http_test.go (two cases added) |
| 8 capabilities cache | app/query/capabilities_test.go TestCachedGetCapabilities_FactoryHydratesAndCachesView now proves the cache hit and the new stamp; the old version proved neither |
| 9 changed_by_support, /me confirmation body | ports/audit_http_test.go TestTenantAudit_ASupportRowSaysSoAndNamesNobody; app/query/audit_test.go; ports/mfa_me_http_test.go TestWriteRecoveryCodes_AnswersTheCodesOnly |
