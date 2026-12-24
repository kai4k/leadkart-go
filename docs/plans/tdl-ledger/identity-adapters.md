# identity: adapters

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
internal/identity/adapters/guard_eviction_test.go | keep | own eviction logic | same file
internal/identity/adapters/home_facts_integration_test.go | keep | read SQL and index use | same file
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
internal/identity/adapters/member_statuses_integration_test.go | delete | status rule is unit-level: identity_facts_test.go; tenant boundary: identity_readers_integration_test.go | identity_facts_test.go, identity_readers_integration_test.go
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
internal/identity/adapters/round12_integration_test.go | keep | no token write on revoke; evict after commit | same file
internal/identity/adapters/saved_views_integration_test.go | merge | cases share one database; authority rule to app/command/saved_views_test.go, visibility to domain/savedview/view_test.go | same file
internal/identity/adapters/security_stamp_cache_test.go | keep | own cache and invalidation logic | same file
internal/identity/adapters/seed_a_integration_test.go | keep | seed helpers, no tests | same file
internal/identity/adapters/stamps_integration_test.go | keep | shared stamp factory, no tests | same file
internal/identity/adapters/tenant_outbox_integration_test.go | merge | duplicate exactly-once test folded into the envelope test | same file
internal/identity/adapters/tenant_repository_pg_test.go | keep | outbox and unique slug; duplicate Add-outbox test deleted (tenant_outbox_integration_test.go) | same file
internal/identity/adapters/tenants_page_explain_integration_test.go | keep | index plan gate | same file
