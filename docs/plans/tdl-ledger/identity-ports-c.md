# TDL ledger: identity ports (part c)

Path is relative to internal/identity/ports.

| File | Verdict | Reason | Proven at |
|---|---|---|---|
| dto_test.go | delete | database proofs despite the name | app/command/joining_credentials_test.go; adapters authority_lock_pg_integration_test, row_lock_integration_test; app/command/login_verify_test.go; domain TestGuardLastOwner; TestPersonChangeGuard_* |
| full_replace_bodies_integration_test.go | merge | rule is ports decoding | ports/full_body_test.go, ports/full_replace_routes_http_test.go |
| humantext_integration_test.go | delete | rule lives in domain | domain text tests; ports/errcodes_test.go |
| identity_contract_gaps_integration_test.go | merge | rules at unit/adapter level | app/query/users_test, member_search_test; app/command revoke_session/session_end/login/refresh tests; domain authority/membership/person/tenant tests; common/httpmw/querytext_test; ports/field_answers_http_test.go; ports/mfa_redaction_test.go |
| identity_view_sorts_integration_test.go | move | SQL ordering | adapters members_sort_paging, permission_request_scope integration tests; app/command/permission_request_access_test; ports/list_and_slug_answers_http_test.go |
| inactive_not_deleted_integration_test.go | merge | lifecycle rules | app/query/roles_test.go; app/command/authority_support_test; ports/authority_errors_test; domain role_test; inventory domain/app/adapters product tests |
| members_registered_notice_integration_test.go | delete | duplicate | internal/notifications/ports/subscribers/members_registered_test.go |
| name_reuse_integration_test.go | delete | constraint and app rules | inventory adapters flow test; companysettings settings_test; app role management tests |
| preferences_integration_test.go | delete | duplicate | domain preference; app TestSavePreferences_*; adapters TestPreferenceStorePG |
| register_tenant_gate_integration_test.go | move | route permission | ports/search_gate_http_test.go (TestRegisterTenant_IsOperatorOnly) |
| register_tenant_validation_integration_test.go | delete | rule lives in domain | domain text tests; ports/errcodes_test.go |
| retained_data_integration_test.go | merge | routes, sign-in parity, status set | route gates; app login tests; adapters search_tenants_status_integration_test.go |
| saved_views_integration_test.go | delete | duplicate | domain TestView_VisibleTo; app TestSavedViews_*; adapters TestSavedViewStorage |
| search_categories_integration_test.go | move | gating, cache, SQL | ports/search_gate_http_test.go; app/query/search_test.go; adapters search_tenants_status_integration_test.go |
| slug_lookup_integration_test.go | move | answers are ports logic | ports/list_and_slug_answers_http_test.go; ports/mfa_redaction_test TestSlugLookups_DecideViaSatisfiesInTenant |
| subscribers/fixture_integration_test.go | delete | glue | with the next file |
| subscribers/subscribers_integration_test.go | merge | subscriber logic and SQL | ports/subscribers unit tests (revoke_families_test.go); adapters refresh_family_person_list_integration_test.go |
| team_import_integration_test.go | delete | app/adapters rules | app TestImportMembers_*; adapters TestImportReads/Writes; common/bulkimporthttp; TestImportLogSubscriber_FromIdentityEvents |
| tenant_default_policy_integration_test.go | move | read default | app/query/tenant_test.go; password_policy_test; domain policy tests; ports/field_answers_http_test.go |
| tenant_suspension_integration_test.go | delete | duplicate | app TestLogin_SuspendedTenant_* and lifecycle tests |
| tenant_version_integration_test.go | delete | duplicate | domain TestTenantVersion_MovesOnlyWithARealSectionChange |
| users_search_integration_test.go | delete | duplicate | adapters TestMemberSearch*; app/query/member_search_test |
| errcodes_test.go | keep | untagged, ports' own logic or gate | itself |
| field_codes_source_arch_test.go | keep | untagged, ports' own logic or gate | itself |
| full_body_test.go | keep | untagged, ports' own logic or gate | itself |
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
