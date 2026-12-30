# companysettings test ledger (ADR 0062)

Paths are under internal/companysettings unless they start with internal/. Neighbours behind
service/ (schedule usage, number series, file info) are passed by the host as real bridges.

## domain, app and contracts

- domain/bankaccount/bankaccount_test.go: keep; account rules and masking.
- domain/commercesettings/settings_test.go: keep; every setting rule, field code and permission split.
- domain/documentsettings/documentsettings_test.go: keep; print settings rules.
- app/command/change_settings_test.go: keep; save, conflict, no-op, seed (took the redelivery and tenant checks).
- app/command/number_series_test.go: keep; a prefix is judged against what Orders already printed.
- app/command/schedule_classes_test.go: keep; usage from the neighbour decides the change.
- app/command/document_settings_test.go: keep; file and bank account checks; masked and full number.
- app/command/bank_accounts_test.go: keep; dropped one duplicate journey (same checks in the TestSaveBankAccount tests) and the nil-clock panics (wiring).
- app/command/seed_settings_test.go: delete; redelivery is in change_settings_test.go; the panic is wiring.
- app/jobs/jobs_test.go: keep; republish fan-out.
- app/query/bank_accounts_test.go: delete; query glue. Masking: domain bankaccount and service/; other company: adapters bank account.
- app/query/document_settings_test.go: delete; query glue. Defaults: domain documentsettings; unsaved row: adapters document settings.
- app/query/print_bank_account_test.go: delete; query glue. Full number on print: app/command/document_settings_test.go.
- app/query/queries_test.go: delete; query glue (defaults are domain; page clamp is shared pagination).
- integrationevents/arch_test.go, mapping_test.go: keep; wire contract.

## adapters (database)

- adapters/bank_account_repository_pg_integration_test.go: keep; round trip, update, paging, RLS.
- adapters/bank_account_explain_integration_test.go: keep; the list uses its index.
- adapters/document_settings_repository_pg_integration_test.go: new; declined save, stale save, round trip, other company.
- adapters/settings_repository_pg_integration_test.go: keep; added the race on a seeded row (fails without FOR UPDATE).
- adapters/settings_history_reader_pg_integration_test.go: keep; history SQL.
- adapters/stored_tenants_lister_pg_integration_test.go: keep; the republish job's tenant list.
- adapters/fixture_integration_test.go: keep; package database fixture.

## ports and service

- ports/bank_accounts_http_test.go, strict_body_test.go, route_registration_arch_test.go, route_spec_arch_test.go: keep.
- ports/http_test.go: keep; added the error to problem mapping.
- ports/subscribers/tenant_registered_test.go: keep.
- service/component_test.go: new; seed event, save, stale, history, support attribution, tax permission, document settings with the printed bank.
- ports/company_settings_integration_test.go: delete; journeys in service/; rules in domain/commercesettings; admin tier in internal/common/authn/admin_tier_test.go; tenant isolation in adapters; printed prefix in app/command/number_series_test.go and internal/orders/adapters/number_series_reader_integration_test.go.
- ports/company_settings_review_integration_test.go: delete; attribution and tax permission in service/; strict bodies in ports/strict_body_test.go; seeded-row race in adapters.
- ports/company_settings_replicas_integration_test.go: move to internal/host; crosses Orders and Inventory.
- ports/document_settings_integration_test.go: move to internal/host; replay, audit row and operator scope come from the host's chain.
- ports/drug_licences_integration_test.go: move to internal/host; Identity's routes behind the public chain.
- ports/testmain_integration_test.go: delete; no database test left in ports/.
