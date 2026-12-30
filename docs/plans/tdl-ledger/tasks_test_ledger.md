# tasks test ledger (ADR 0062)

Paths are under internal/tasks. Neighbours (identity: members, team, task permission) are interfaces in
app/command; service/ takes them as `Neighbours` and the host and worker pass the real bridges.

## domain, app, integrationevents: keep

- domain/workitem/workitem_test.go: keep; aggregate rules and transitions.
- app/command/auto_create_cheque_test.go: keep; orchestration: dedupe by source, replace on a new due date.
- app/command/auto_create_test.go: keep; orchestration of the lead-assigned create and complete.
- app/command/bulk_reassign_work_items_test.go: keep; per-item outcomes.
- app/command/create_work_item_test.go: keep the create rules (inactive assignee); the transition, cancel-reason and overdue tests were glue, proven in domain/workitem and app/command/transitions_test.go.
- app/command/fakes_test.go: keep; fakes of the neighbour ports.
- app/command/member_handover_test.go: keep; who receives what.
- app/command/move_lead_work_items_test.go: keep; orchestration.
- app/command/reassign_work_item_test.go: keep; who may reassign to whom.
- app/command/transitions_test.go: keep; who may start, complete, cancel.
- app/jobs/overdue_scan_test.go: keep the scan; the constructor-argument test was removed (framework wiring).
- app/query/queries_test.go: delete; query glue. Tenant and missing row: adapters/work_item_repository_pg_integration_test.go (ReadsAndRollback); 404 and scope: ports/scope_test.go.
- app/query/handover_summary_test.go: delete; query glue. Counts: adapters/lead_link_integration_test.go; answer: ports/http_bulk_test.go.
- app/query/list_assignments_test.go: delete; query glue. History: adapters/work_item_repository_pg_integration_test.go; trail: ports/http_bulk_test.go.
- integrationevents/arch_test.go: keep; event shape gate.

## ports: unit tests only, no database

- ports/http_test.go: keep; request parsing and problem mapping.
- ports/scope_test.go: keep; who sees whose tasks, decided in the handler.
- ports/http_bulk_test.go: keep; bulk request parsing and answers.
- ports/list_query_test.go: new; list query rules (filters, sorts, refusals).
- ports/route_registration_arch_test.go, route_spec_arch_test.go: keep; route gates.
- ports/subscribers/cheque_events_test.go, lead_assigned_test.go: keep; event to command mapping.
- ports/testmain_test.go: keep; seals the list specs.
- ports/tasks_list_integration_test.go: delete; query rules in ports/list_query_test.go, SQL in adapters/.
- ports/task_members_states_integration_test.go: delete; identity/adapters TestReportingTreePG_IsCurrentMember, app/command/create_work_item_test.go (inactive assignee), service/component_test.go (left member refused).
- ports/testmain_runtests_test.go, runtests_integration_test.go: delete; test plumbing for the two files above.

## adapters (database): all keep

- work_item_repository_pg_integration_test.go: new; one open task per source, rollback, missing row, tenant isolation, overdue scan, history. Sabotage-checked.
- assigned_by_explain, handover_reads_explain, web_reads_explain (_integration_test.go): keep; plan gates.
- lead_link, staff_stamp, work_item_lock, work_item_walk (_integration_test.go): keep; our SQL, constraints, locks.
- fixture_integration_test.go: keep; TestMain.
- worksqlgen/worksqlgen_test.go: keep; generated-query gate.

## service

- service/component_test.go: new; manual task journey, cheque follow-up moving with its lead and closing, a leaver's tasks moving to the receiver.
