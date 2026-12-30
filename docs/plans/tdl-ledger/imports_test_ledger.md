# imports test ledger (ADR 0062)

Paths are under internal/imports unless they start with internal/. No business module neighbours: the
per-row kinds reach imports through their published chunk events, so service/ takes no Neighbours.

## adapters (database): all keep

- importlog_repository_pg_integration_test.go: keep; round trip, RLS, keyset list, rollback, chunk ledger.
- ledger_inbox_pg_integration_test.go: keep; twin index, lock order, NUL, tenant reads. Added: another company's UpdateByID is ErrNotFound.
- apply_chunk_integration_test.go: keep; convergence in either order, claimed keys under RLS, apply+record in one transaction.
- imports_completeness_counts_pg_integration_test.go: keep; our SQL.
- inbox_edit_pg_integration_test.go: keep; our SQL.
- import_inbox_explain_integration_test.go: keep; plan gates.
- projection_integration_test.go: keep; the two 10s wall-clock limits are now statement budgets (a statement per row is what would outlast a handler attempt).
- fixture_integration_test.go: keep; TestMain.

## service (component)

- service/component_test.go: new; held chunks -> log and inbox -> edit, dismiss, another company sees nothing.

## app

- app/command/apply_chunk_test.go: keep (orchestration, idempotency); TestFakeClaimedKeys_KeepsCompaniesApart deleted (test of a fake).
- app/command/edit_row_test.go: keep; what is saved and refused.
- app/command/record_chunk_test.go: keep; first chunk, redelivery, per-row and retry.
- app/query/get_inbox_row_test.go: keep; kind permissions and the children cap live in these handlers.
- app/query/get_held_row_test.go: keep; maps the missing row to the kernel's ErrHeldRowNotFound.
- app/query/get_import_test.go: delete (query glue). Stale-at-clock: domain/importlog/entry_test.go; other company: adapters RoundTripAndRLS and ports/http_test.go not-found.
- app/query/list_imports_test.go: delete (query glue). Paging: ports/http_test.go and adapters keyset list.

## domain, integration events

- domain/importlog/entry_test.go, domain/inbox/row_test.go: keep; rules.
- domain/inbox/inboxtest/fake_repository_test.go: delete (test of a fake). Open twin and waiting children: adapters/ledger_inbox_pg_integration_test.go.
- integrationevents/arch_test.go, released_test.go: keep; wire shape.

## ports

- ports/http_test.go, inbox_http_test.go: keep; permissions, problem mapping, parsing.
- ports/route_registration_arch_test.go, route_spec_arch_test.go: keep; route gates.
- ports/subscribers/chunks_test.go, identity_chunks_test.go, inventory_chunks_test.go, orders_chunks_test.go, purchase_chunks_test.go: keep; each event's mapping to its chunk and tenant refusal.
- ports/import_conformance_integration_test.go: move to internal/host/import_conformance_integration_test.go; it composes imports, inventory, orders and purchase, so it belongs to the composition root. TestWithin_ReleasesAStepBlockedOnTheConnection deleted (test of the test's watchdog).
- ports/import_inbox_integration_test.go: delete. Edit keeps the row open with children waiting: service/component_test.go. Another company: component test and the adapter assertion above.
- ports/testmain_integration_test.go: delete with the database tests.
