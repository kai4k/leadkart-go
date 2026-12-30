# TDL ledger: people

Rules in `domain/`, orchestration in `app/`, SQL in `adapters/`, wiring in `service/` (`NewApplication`; the host passes the hierarchy reader as `Neighbours.Team`).

| Test file (`internal/people/`) | Verdict | Reason / where the check is proven now |
|---|---|---|
| adapters/attendance_explain_integration_test.go | keep | the query uses its index |
| app/command/attendance_test.go | keep | orchestration, night shift included |
| app/command/workday_test.go | keep | what the handlers save |
| app/query/attendance_test.go | keep | not-started answer, business day at +05:30 |
| app/query/workday_test.go | keep, one test deleted | business-year default is logic. `TestGetWorkdayPolicyHandler` was glue: the defaults are `workdaypolicy.Defaults`, returned by `New` |
| domain/attendance/day_test.go | keep, extended | added note limit, missing fields, not started |
| domain/holiday/holiday_test.go | keep, extended | added required fields, rename, length limits |
| domain/workdaypolicy/calendar_test.go | keep | rule |
| domain/workdaypolicy/policy_test.go | keep | rule |
| integrationevents/arch_test.go | keep | arch gate |
| ports/route_registration_arch_test.go | keep | arch gate |
| ports/route_spec_arch_test.go | keep | route contract gate |
| ports/people_integration_test.go | delete | who may configure and who reads a day: service/component_test.go; round trips, one active holiday per date, start-once, end-once, stale version, tenant isolation, outbox: adapters/*_repository_pg_integration_test.go; refusals: domain; idempotent replay is host middleware |
| ports/testmain_integration_test.go | delete | no database test left in ports |
| adapters/people_store_pg_integration_test.go | new | policy and holiday SQL |
| adapters/attendance_repository_pg_integration_test.go | new | day SQL, races, keyset list |
| service/component_test.go | new | routes, permissions and reporting line over the real wiring |
