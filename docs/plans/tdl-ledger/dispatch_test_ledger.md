# TDL test ledger — dispatch (ADR 0062)

Paths are under `internal/dispatch/`. One line per test file.

| File | Verdict | Reason / where the check is proven now |
|---|---|---|
| adapters/consignment_note_reader_integration_test.go | keep | our SQL: filters, keyset walks, sorts with undated notes last, index use |
| adapters/consignment_note_repository_pg_integration_test.go | keep, added | round trips, updates, constraints; added: another tenant sees and updates nothing |
| adapters/fixture_integration_test.go | keep | TestMain and pool |
| adapters/dispatch_home_figures_integration_test.go | keep | our SQL |
| adapters/order_reopen_integration_test.go | keep | our SQL: reopen record and the order's note lock |
| adapters/dispatch_saga_stall_explain_integration_test.go | keep | index use |
| adapters/dispatch_saga_stall_integration_test.go | keep | our SQL |
| adapters/stall_era_fixtures_test.go | keep | helpers |
| adapters/notesqlgen/notesqlgen_test.go | keep | generated SQL matches its generator |
| app/command/bulk_dispatch_test.go | keep | orchestration: what is skipped and why |
| app/command/create_consignment_note_test.go | keep | orchestration: what is saved (late create, reopen, cancel) |
| app/command/request_dispatch_test.go | keep, merged | orchestration; holds the seed helpers of the deleted status_transitions file |
| app/command/settle_dispatch_test.go | keep | orchestration of the Orders answer |
| app/command/status_transitions_test.go | delete | glue over UpdateByID; edges in domain `TestNote_PersonEdges`, `TerminalGuards`, `SkipInTransit`; empty reason added to `MarkFailed_FromAnyNonTerminal`; happy path in service/component_test.go |
| app/query/list_test.go | keep, one test deleted | scope binding, cursor, business day; `ReaderFailureFails` was error pass-through |
| app/query/names_test.go | keep | batched naming rule |
| app/query/queries_test.go | keep | stalled rule; wiring refuses a nil rule |
| domain/consignmentnote/consignmentnote_test.go | keep, added | rules; added empty failure reason |
| domain/consignmentnote/eway_test.go | keep | e-way rule |
| integrationevents/arch_test.go | keep | event contract |
| integrationevents/mapping_test.go | keep | domain event to wire mapping |
| integrationevents/saga_events_test.go | keep | event contract |
| ports/bulk_http_test.go | keep | skip codes on the wire |
| ports/dispatch_bulk_integration_test.go | delete | skips: app `bulk_dispatch_test`, ports `bulk_http_test`; blank docket: domain; command replay: common middleware |
| ports/dispatch_flow_integration_test.go | move | service/component_test.go `ANoteIsCreatedDispatchedAndDelivered` |
| ports/dispatch_gate_integration_test.go | delete | expired stock: inventory stock request tests and host `dispatch_saga_integration_test`; cancelled order: host saga and subscriber tests |
| ports/dispatch_list_integration_test.go | delete | filter errors: `errcodes_test`; paging and sorts: adapters reader test; cursor binding: `list_http_test` |
| ports/dispatch_missing_field_integration_test.go | delete | app `request_dispatch_test` address checks; 422 body now in ports `http_test` |
| ports/dispatch_note_lead_integration_test.go | delete | component test reads the order's customer through the order-lead neighbour |
| ports/dispatch_scope_integration_test.go | delete | ports `scope_test` 404 matrix; role grant: identity `role_catalog_test` |
| ports/errcodes_test.go | keep | error to problem, parsing |
| ports/http_test.go | keep, added | handler mapping |
| ports/list_http_test.go | keep | cursor binding |
| ports/route_registration_arch_test.go | keep | route contract |
| ports/route_spec_arch_test.go | keep | route contract |
| ports/scope_test.go | keep | who sees what |
| ports/testmain_test.go | keep | seals list specs |
| ports/runtests_integration_test.go, testmain_runtests_test.go | delete | ports no longer has database tests |
| ports/subscribers/dispatch_outcome_test.go | keep | subscriber decisions |
| ports/subscribers/order_cancelled_test.go | keep | subscriber decisions |
| ports/subscribers/order_packed_test.go | keep | subscriber decisions |
| ports/subscribers/order_reopened_test.go | keep | subscriber decisions |
| service/component_test.go | new | create, dispatch, deliver; packed order cancelled |
