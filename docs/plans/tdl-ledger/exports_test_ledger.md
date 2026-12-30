# exports test ledger (ADR 0062)

Paths are under internal/exports unless they start with internal/. No business module neighbours:
other modules hand in file builders, so service/ takes `[]app.Builder`.

## domain and app

- domain/exportrequest/exportrequest_test.go: keep; admission cap, dedupe and lifecycle rules.
- app/jobs/build_export_test.go: keep; the build job orchestrates permission, build, store and failure.
- app/query/export_test.go: keep; who may see or download a file is decided in the handlers.
- app/command/request_export_test.go: delete; the handler is New + Add. Cap: domain TestAdmit and the adapter race.
- app/jobs/purge_export_requests_test.go: new; 7-day cutoff, one tenant's failure stops no other.

## adapters (database)

- adapters/exportrequest_pg_integration_test.go: new; round trip, outbox row, rollback, missing and other company, the cap under concurrency (fails with the member lock removed), purge.
- adapters/build_enqueuer_integration_test.go: new; a redelivered ask leaves one job.
- adapters/testmain_integration_test.go: move (from ports/); package TestMain and goleak.

## ports and service

- ports/http_test.go: new, no database; 200, 404 for another member, 409, 410, 403.
- ports/exports_integration_test.go: delete; dedupe and cap: adapter race and domain TestAdmit. Other member or company: ports/http_test.go and adapter. 409, 410, 403: ports/http_test.go. Audit row: internal/host/export_file_audit_integration_test.go.
- ports/jobs_integration_test.go: delete; purge: app/jobs/purge_export_requests_test.go and adapter purge. One job per redelivery: adapters/build_enqueuer_integration_test.go.
- ports/route_spec_arch_test.go, integrationevents/arch_test.go: keep; gates.
- service/component_test.go: new; asked file is built by the subscriber path and downloaded.
- internal/host/export_file_audit_integration_test.go: move (from ports/); the audit row comes from the served chain.
