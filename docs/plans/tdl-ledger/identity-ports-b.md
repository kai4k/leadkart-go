# TDL ledger: identity/ports, part b (sign-in, sessions, recovery, impersonation)

Owed to service/ component tests: password sign-in + refresh, password change ending sessions, one-device, impersonation, admin reset then forced change, MFA sign-in/step-up with `Cache-Control: no-store`, company choice.

| path | verdict | reason | where proven now |
|---|---|---|---|
| internal/identity/ports/audit_http_test.go | keep | ports own parsing/DTO of audit queries | itself |
| internal/identity/ports/company_choice_http_test.go | keep | ports DTO shape and no-store headers | itself |
| internal/identity/ports/device_token_openapi_arch_test.go | keep | device token header contract | itself |
| internal/identity/ports/mfa_me_http_test.go | keep | device token and session parsing | itself |
| internal/identity/ports/mfa_openapi_arch_test.go | keep | MFA OpenAPI contract | itself |
| internal/identity/ports/mfa_redaction_test.go | keep | secret redaction of ports DTOs | itself |
| internal/identity/ports/account_recovery_budgets_integration_test.go | delete | database test in ports | app/command budget tests (user create, refresh, email change, admin reset, reactivate) |
| internal/identity/ports/account_recovery_integration_test.go | delete | database test in ports | app/command credentials_test.go, emailchange domain; adapters email_change_race; ports credentials_http_test.go |
| internal/identity/ports/account_recovery_matrix_integration_test.go | delete | database test in ports | adapters email_change_race + ListPending; notifications subscribers email_change_test.go; app/query email_change_approvers_test; command mfa_server_reset_test/step_up_test; temp password has no event field. Home widget count: owed to component/E2E |
| internal/identity/ports/account_recovery_reactivation_integration_test.go | delete | database test in ports | app/command user_management_test TestReactivate*, register tenant returning-owner test |
| internal/identity/ports/account_states_integration_test.go | delete | database test in ports | transfer_reports_test (left refused, switched-off allowed), user_management_test (not left), MarkLeft tests; ports credentials_http_test.go, authority_errors_test.go |
| internal/identity/ports/audit_actor_filter_integration_test.go | delete | database test in ports | adapters audit filter tests; audit_http_test.go |
| internal/identity/ports/audit_actor_integration_test.go | delete | database test in ports | app/query audit tests |
| internal/identity/ports/audit_actor_names_integration_test.go | delete | database test in ports | app/query audit tests |
| internal/identity/ports/audit_support_integration_test.go | delete | database test in ports | app/query audit tests; audit_http_test.go |
| internal/identity/ports/company_choice_integration_test.go | delete | database test in ports | app/command TestChooseCompany_*; adapters TestPersonRepository_UpdateByID_ConcurrentWriters (replay race); switch-off tests |
| internal/identity/ports/enumeration_integration_test.go | delete | database test in ports | app/command login tests; adapters TestLockoutStorage |
| internal/identity/ports/impersonation_liveness_integration_test.go | delete | database test in ports | adapters TestSecurityStampValidator_IsSessionLive/EndSession; common/authn |
| internal/identity/ports/impersonation_platform_tenant_integration_test.go | delete | database test in ports | app TestCreateImpersonationSession_RefusesThePlatformTenant |
| internal/identity/ports/impersonation_reach_integration_test.go | delete | database test in ports | common/authn impersonation_refusal_test; architecture session_policy_arch_test |
| internal/identity/ports/impersonation_scoped_token_integration_test.go | delete | database test in ports | common/jwt tests; app impersonation_test |
| internal/identity/ports/impersonation_tenant_name_integration_test.go | delete | database test in ports | glue; adapters CompanyDirectoryPG |
| internal/identity/ports/known_device_header_integration_test.go | delete | database test in ports | ports mfa_me_http_test.go |
| internal/identity/ports/known_device_integration_test.go | delete | database test in ports | app TestKnownBrowser_*; adapters TestDeviceTrust |
| internal/identity/ports/login_attempts_left_integration_test.go | delete | database test in ports | app login/mfa tests; ports signin_refusals_http_test.go |
| internal/identity/ports/login_captcha_integration_test.go | delete | database test in ports | app TestSignInCaptcha_*; adapters TestUsedCaptchas_*; ports signin_refusals_http_test.go |
| internal/identity/ports/login_limit_integration_test.go | delete | database test in ports | host TestPublicChain_TheProductionSignInLimit..., route_ratelimit_test; app budget tests |
| internal/identity/ports/login_parity_integration_test.go | delete | database test in ports | app login tests; argon2 gate_test; ports signin_refusals_http_test.go; common/authn idempotency_scope_test (command id ignored) |
| internal/identity/ports/mfa_hardening_integration_test.go | delete | database test in ports | app mfa tests; common/authn step-up window. NOT PROVEN below component: no-store on MFA enrolment/confirm/me-mfa answers |
| internal/identity/ports/mfa_login_integration_test.go | delete | database test in ports | app/command mfa_login_test, TestMfaCodes_* |
| internal/identity/ports/mfa_step_up_integration_test.go | delete | database test in ports | common/authn TestTenantScope_StepUpWindow; app TestStepUpHandler_*, TestMeMfa*, TestMfaResetHandler_* |
| internal/identity/ports/multi_company_integration_test.go | delete | database test in ports | app TestSwitchCompany_*, TestLogin_*Company*, per-company switch-off/mark-left tests |
| internal/identity/ports/must_change_password_integration_test.go | delete | database test in ports | common/authn session_policy_test.go |
| internal/identity/ports/one_device_integration_test.go | delete | database test in ports | app login/choose tests; adapters concurrent person writers, IsSessionLive |
| internal/identity/ports/owner_relink_integration_test.go | delete | database test in ports | crm subscribers owner_relink_test.go; adapters TestMemberMobile; app TestUpdateUserProfile_Mobile (picker phone not checked) |
| internal/identity/ports/password_policy_integration_test.go | delete | database test in ports | domain TestPasswordPolicy_*; app create/change password policy tests; query TestGetOwnPasswordPolicy_*; adapters backlog_probe |
| internal/identity/ports/refresh_absolute_integration_test.go | delete | database test in ports | domain TestRotateWithGrace_AbsoluteLifetime; app TestRefresh_AbsoluteLifetime; ports signin_refusals_http_test.go |
| internal/identity/ports/refresh_grace_client_integration_test.go | delete | database test in ports | domain family_test; app refresh_test |
| internal/identity/ports/refresh_grace_integration_test.go | delete | database test in ports | domain family_test; app refresh_test; adapters rotation/revocation serialise |
| internal/identity/ports/security_stamp_invalidation_integration_test.go | delete | database test in ports | adapters IsFresh; app TestChangePassword_* |
| internal/identity/ports/session_revoke_integration_test.go | delete | database test in ports | app revoke_session_test, sessions_test |
| internal/identity/ports/suspended_person_integration_test.go | delete | database test in ports | app login/refresh suspension tests; domain person |
| internal/identity/ports/user_activation_integration_test.go | delete | database test in ports | app activation tests |
