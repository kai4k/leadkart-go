# TDL ledger: home

Home owns no data: no domain, no adapters. Its rules are in `app/query`, its wiring is proven by `service/component_test.go`.

| Test file (`internal/home/`) | Verdict | Reason / where the check is proven now |
|---|---|---|
| app/query/approval_queue_test.go | keep | orchestration over the three queues with fakes |
| app/query/completeness_test.go | keep | composition of the counters |
| app/query/summary_test.go | keep | widgets, permissions, lead scope |
| app/query/today_order_test.go | keep | ordering rule of "Today" |
| app/query/widgets_test.go | keep | per-widget rules |
| ports/caller_test.go | keep | the port's own mapping of the token |
| ports/completeness_http_test.go | keep | gate and wire shape of the port |
| ports/http_test.go | keep | wire DTO against openapi |
| ports/route_spec_arch_test.go | keep | route contract gate |
| ports/data_completeness_integration_test.go | delete | gate, kind order, staff scope: service/component_test.go (`TestComponent_DataCompleteness_*`), ports/completeness_http_test.go; each module's counts: that module's adapters |
| ports/home_approvals_integration_test.go | delete | queue/SQL/policy parity: identity/app/command `TestOldestDecidable_CountIsTheQueueTheSQLAndThePolicyAgree`; Home side: app/query approval_queue_test.go, widgets_test.go, ports/caller_test.go |
| ports/home_scope_integration_test.go | delete | scope reaches the reads: app/query `TestDispatchWidgets_ReadInsideTheCallersLeadScope`, service `TestComponent_HomeSummary_ReadsInsideTheCallersLeadScope`; the SQL: dispatch/adapters `TestHomeFacts_State_UnderARestrictedScope_*` |
| ports/home_summary_integration_test.go | delete | service/component_test.go (`TestComponent_HomeSummary_*`) |
| ports/home_perf_integration_test.go | move → service/perf_integration_test.go | only latency guard of the wired Home |
| ports/testmain_integration_test.go | move → service/ | goes with the only database test left |

hosttest: `home_scope.go` (`OrderOnLead`, `PendingNote`) deleted, its only user was the scope test.
