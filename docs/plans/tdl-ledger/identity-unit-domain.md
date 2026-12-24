# identity: domain, identitytest, integrationevents (unit)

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
internal/identity/domain/passwordpolicy/bases_test.go | keep | domain rule table tests for passwordpolicy | here (domain unit)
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
internal/identity/domain/signin/switched_off_test.go | keep | domain rule table tests for signin | here (domain unit)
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
internal/identity/domain/passwordpolicy/checker_test.go | delete | glue: Noop returns false,nil; its only other line a compile check | app/command tests and adapters pass passwordpolicy.Noop{} as Checker; bases_test.go keeps the package tested
