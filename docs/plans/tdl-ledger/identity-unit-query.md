# TDL ledger: identity unit, app (except command)

path | verdict | reason | proven where
---|---|---|---
internal/identity/app/query/active_holders_of_test.go | delete | forwarding query; only asserted a zero-input guard | none needed
internal/identity/app/query/ancestors_test.go | delete | forwarding query; only asserted a zero-input guard | none needed
internal/identity/app/query/is_current_member_test.go | delete | forwarding query; only asserted a zero-input guard | none needed
internal/identity/app/query/ranked_holders_test.go | delete | forwarding query; only asserted a zero-input guard | none needed
internal/identity/app/query/audit_test.go | keep (trimmed) | operator hiding, one-lookup naming, cursor binding, filters; guard/projection/panic tests cut | itself
internal/identity/app/query/authority_from_test.go | keep | claims to authority security rules | itself
internal/identity/app/query/capabilities_test.go | keep (trimmed) | active-company switch list and stamp-keyed cache; projection/error/panic tests cut | itself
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
internal/identity/app/query/helpers_test.go | delete | helpers only served deleted guard and panic tests | -
internal/identity/app/query/impersonation_test.go | delete | list projection and guards, no access rule | none needed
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
internal/identity/app/query/roles_test.go | delete | role reads: projection, parent lookup, passthrough | none needed
internal/identity/app/query/saved_views_test.go | keep | visibility rule | itself
internal/identity/app/query/search_test.go | keep (trimmed) | clamps, partial result, caching; panic test cut | itself
internal/identity/app/query/sessions_test.go | keep (trimmed) | only own session marked current; the rest was glue | itself
internal/identity/app/query/signed_in_elsewhere_recipients_test.go | keep | recipient rule | itself
internal/identity/app/query/target_people_test.go | keep | target rank | itself
internal/identity/app/query/tenant_test.go | delete | projection of a read | default policy: domain/tenant/settings_test.go TestSettings_EffectivePasswordPolicy_ZeroIsTheDefaultAndAStoredPolicyIsKept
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
