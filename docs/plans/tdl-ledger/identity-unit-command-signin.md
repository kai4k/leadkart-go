# identity unit tests: command sign-in slice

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
internal/identity/app/command/flow_integration_test.go | delete | register/login/refresh/logout and permission gate are wiring; three checks moved | owner-address retry: internal/identity/app/command/login_test.go; duplicate address: internal/identity/adapters/person_repository_pg_test.go; session target: internal/identity/adapters/session_locks_integration_test.go; HTTP journey and permission gate: NOT proven until component tests exist
internal/identity/app/command/login_concurrency_integration_test.go | delete | counter serialisation is an adapter proof | TestRegisterFailedLogins_ConcurrentAttemptsAreSerialisedOnTheRow in internal/identity/adapters/lockout_atomic_integration_test.go; parity in internal/identity/app/command/login_test.go
internal/identity/app/command/login_race_integration_test.go | delete | orchestration proven with fakes; row lock moved | login_test.go; internal/identity/adapters/session_locks_integration_test.go; lockout_atomic_integration_test.go
internal/identity/app/command/password_sessions_integration_test.go | delete | revocation rules are unit tests; serialisation moved | company_session_test.go (RevokesEveryFamily, FamilyRevokedAfterThePersonRead); revoke_session_test.go (reason kept); internal/identity/adapters/session_locks_integration_test.go
internal/identity/app/command/password_sessions_wiring_integration_test.go | delete | helper only | n/a
internal/identity/adapters/session_locks_integration_test.go | new | row locks and ambient transaction, sabotage-checked | itself
