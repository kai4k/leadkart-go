# identity ledger: ports-a (authorization and permissions)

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
| ports/authority_attacks_stale_integration_test.go | delete | 1 DB tests: stale actor | domain/authority/*_test (NarrowedBy); app/command/authority_support_test (fresh actor re-read) |
| ports/authz_integration_test.go | delete | 4 DB tests: route permission gates, self/tenant checks | architecture TestArch_BFFRouteGateTable; common/authn authorize_test |
| ports/hierarchy_round6_integration_test.go | delete | 3 DB tests: unchanged save, admin lifecycle, role edit while held | app/command/authority_support_test; domain/authority/*_test; architecture TestArch_BFFRouteGateTable |
| ports/leaver_handover_integration_test.go | delete | 1 DB tests: handover settles reports and requests | app/command/handover_test, transfer_reports_test; adapters member_handover_pg test |
| ports/member_picker_reach_integration_test.go | delete | 2 DB tests: picker reach | app/query/member_search_test; adapters member_search(_within) tests; picker_http_test |
| ports/membership_rank_integration_test.go | delete | 1 DB tests: commands act only down the ladder | app/command/authority_support_test; domain/authority/*_test (rank) |
| ports/mutation_dto_roles_integration_test.go | delete | 1 DB tests: write body equals GET | glue: writeRoleResult calls readRoleDto via httpanswer.Answer; common/httpanswer TestMutation |
| ports/mutation_dto_tenants_persons_integration_test.go | delete | 3 DB tests: write body equals GET | glue: handlers answer through the read path via httpanswer; common/httpanswer TestMutation |
| ports/mutation_dto_users_integration_test.go | delete | 1 DB tests: write body equals GET | glue: writeUserResult calls readUserDto via httpanswer.Answer; common/httpanswer TestMutation |
| ports/mutation_view_gate_integration_test.go | delete | 2 DB tests: writer without view gets 204 | write_answers_http_test; common/httpanswer TestMutation |
| ports/operator_exemption_integration_test.go | delete | 3 DB tests: operator/ownership exemptions | domain/authority/*_test; common/authn tenant_scope_test, scope_policy_test |
| ports/overrides_version_integration_test.go | delete | 2 DB tests: stale overrides form | app/command/user_authz_test (stale form, rank before version); domain/authority/*_test (OverridesVersion); errcodes_test |
| ports/path_tenant_header_integration_test.go | delete | 3 DB tests: path tenant vs X-Tenant-Id | common/authn tenant_scope_test, scope_policy_test; authorize_test |
| ports/people_directory_integration_test.go | delete | 2 DB tests: leaver filter, member names | app/query/users_test, member_names_test; adapters member_names_integration_test; picker_http_test (id list refusals) |
| ports/people_lifecycle_integration_test.go | delete | 1 DB tests: deactivate and move reports | app/command/user_activation_test, transfer_reports_test, handover_test |
| ports/permission_request_authority_integration_test.go | delete | 3 DB tests: who decides a request | domain/authority/*_test; app/command/permission_request_test, permission_request_access_test |
| ports/permission_request_cancel_race_integration_test.go | delete | 1 DB tests: cancel vs approve | app/command/permission_request_test (CancelPermissionRequest_TakesTheTenantAuthorityLock); adapters authority_lock_pg tests |
| ports/permission_request_escalation_integration_test.go | delete | 5 DB tests: request escalation | domain/authority/*_test; app/command/permission_request_test, permission_request_access_test |
| ports/permission_request_hidden_decider_integration_test.go | delete | 1 DB tests: decider who cannot view | common/httpanswer TestMutation (hidden); app/command/permission_request_access_test |
| ports/permission_request_history_integration_test.go | delete | 1 DB tests: requester history paging | adapters permission_request_scope_integration_test |
| ports/permission_request_round5_integration_test.go | delete | 3 DB tests: can_approve truth, expiry cap, concurrent approvals | app/command/permission_request_test, permission_request_access_test; adapters permission_request_decidable_agreement, authority_lock_pg tests |
| ports/profile_authority_integration_test.go | delete | 1 DB tests: profile edit rank gate | app/command/authority_support_test; domain/authority/*_test; UpdateUserProfile goes through authorityWriter.updateMember |
| ports/reporting_history_integration_test.go | delete | 1 DB tests: manager changes kept | app/command/reporting_history_test; app/query reporting_history_test; adapters reporting_history_pg test |
| ports/role_authority_chain_integration_test.go | delete | 1 DB tests: request then role command chain | domain/authority/*_test; app/command/permission_request_test, permission_request_access_test; app/command/role_management_test |
| ports/role_authority_integration_test.go | delete | 1 DB tests: role command policy | app/command/role_management_test; domain/authority/*_test |
| ports/role_holders_integration_test.go | delete | 2 DB tests: role edits: reporting line, stale tokens | app/command/role_management_test (re-level, holders rotate); adapters role_holders, stamps tests; common/authn authn_test (stale 401) |
| ports/stale_actor_integration_test.go | delete | 6 DB tests: actor changed since token | domain/authority/*_test (NarrowedBy); app/command/authority_support_test; common/authn RequireFreshStamp tests |
| ports/tenant_lookup_authority_integration_test.go | delete | 3 DB tests: slug lookup authority | mfa_redaction_test TestSlugLookups_DecideViaSatisfiesInTenant |
| ports/tenant_scope_integration_test.go | delete | 3 DB tests: operator tenant scope | common/authn tenant_scope_test, scope_policy_test |
| ports/tenant_scope_matrix_integration_test.go | delete | 5 DB tests: scope matrix | common/authn tenant_scope_test, scope_policy_test; architecture TestArch_BFFRouteGateTable (scope column) |
| ports/tenant_scope_policy_integration_test.go | delete | 6 DB tests: scope policy | common/authn tenant_scope_test, scope_policy_test |
| ports/tenant_scope_security_integration_test.go | delete | 5 DB tests: scope refusals | common/authn tenant_scope_test, scope_policy_test |
| ports/authority_errors_test.go | keep | ports error mapping; gained status+code table | itself |
| ports/permission_requests_list_test.go | keep | ports sort/filter grammar | itself |
| ports/picker_http_test.go | new | picker ?for= permission and reach, names id-list refusals | itself |
| ports/write_answers_http_test.go | new | writer without view gets 204, nothing read | itself |
