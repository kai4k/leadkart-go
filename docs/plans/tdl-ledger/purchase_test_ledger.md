# TDL test ledger: purchase

Test files of the module: 123 -> 114; test functions: 598 -> 549; database test files: 45 -> 37 (none left in ports/).

path | verdict | reason | where proven now (move/delete)
--- | --- | --- | ---
internal/purchase/app/command/apply_credit_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/apply_import_credits_test.go | delete (1 test) | EveryBatchLeavesItsEvent was fake-only | domain/creditapplication/creditapplication_test.go (Applied event)
internal/purchase/app/command/apply_policy_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/cancel_bill_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/cancel_goods_receipt_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/cancel_payment_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/credit_settlement_test.go | delete (2 tests) | nil-reader constructor glue; rest keep (lock order, pre-lock refusals, read-count guards) | - (constructor glue)
internal/purchase/app/command/debit_note_commands_test.go | delete (part of 1 test) | credit-note half is glue + domain rule; renamed to TestIssueDebitNoteHandler_AShortNoteIsIssuedAtOnce | domain/debitnote TestRecordCreditNote
internal/purchase/app/command/fill_opening_payable_number_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/order_request_parsing_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/import_opening_payable_rows_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/import_opening_payables_test.go | delete (1 test) | command-id check is shared bulkimport behaviour | internal/common/bulkimport chunk_test.go, start_test.go TestCheckStart
internal/purchase/app/command/import_suppliers_test.go | delete+merge | by-hand licence refusal, taken-GSTIN reactivate, command-id, DTO key, clashes, author refusals are glue or proven lower; holds-on-event merged into CommitHoldsToFixRows; operator author kept | domain/supplier supplier_test.go, clashes_test.go; app/command/supplier_commands_test.go; common/bulkimport start_test.go
internal/purchase/app/command/post_goods_receipt_test.go | move+delete | cancelled-order refusal moved to domain; accept-variance, duplicate invoice, round-off, all-rejected half deleted; rest keep | domain/purchaseorder TestLifecycle; domain/bill TestNew_RateVarianceHoldsTheBill, TestNew_InvoiceTotalAndRoundOff, TestPurchaseTolerancesAreTheCompanys; adapters bill_repository_pg_integration_test.go; stock_outcomes_test.go
internal/purchase/app/command/preview_bill_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/purchase_order_commands_test.go | delete (2 tests + tenant block) | change handlers glue; transitions are domain; tenant scoping is the adapter's | domain/supplier TestDeactivateReactivate; domain/material/material_test.go; domain/purchaseorder TestLifecycle; adapters/supplier_bulk_integration_test.go
internal/purchase/app/command/record_payment_test.go | delete (2 of its tests) | repeated/cancelled-reference tests only exercised the fake's unique constraint; rest keep | adapters/credit_applications_integration_test.go TestRecordPayment_ARepeatedReferenceIsRefused, TestRecordPayment_ACancelledPaymentsReferenceMayBeRecordedAgain
internal/purchase/app/command/reverse_credit_application_test.go | delete (1 test) | refusals are domain rules; rest keep | domain/creditapplication TestNewReversal_RefusesAReversalAndASecondReversal
internal/purchase/app/command/stock_outcomes_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/command/supplier_commands_test.go | keep | handler orchestrates (neighbours, locks, paths, failures); asserts saved/sent | -
internal/purchase/app/jobs/due_scan_test.go | keep | job orchestration: once-a-day emit | -
internal/purchase/app/query/credit_applications_test.go | keep | handler has logic (filter refusal, tenant guard, composing/sorting), not pure forwarding | -
internal/purchase/app/query/import_credit_preview_test.go | delete (2 tests) | unknown-import is error wrapping; credit-without-bills is common rule; business-day and per-supplier keep | internal/common/settlement/import_test.go TestProposeImport_CreditWithoutBillsStaysLeft
internal/purchase/app/query/print_test.go | delete (file) | one-line forwarding to docnumber.Format and company.BusinessDay | domain/docnumber TestFormat; domain/company/businessday_test.go
internal/purchase/app/query/queries_test.go | delete (part of 1 test) | GetMaterial forwarding dropped, ledger tenant guard kept and renamed; rest keep | glue
internal/purchase/app/query/reorder_test.go | keep | handler has logic (filter refusal, tenant guard, composing/sorting), not pure forwarding | -
internal/purchase/app/query/search_test.go | keep | handler has logic (filter refusal, tenant guard, composing/sorting), not pure forwarding | -
internal/purchase/app/query/supplier_credits_test.go | keep | handler has logic (filter refusal, tenant guard, composing/sorting), not pure forwarding | -
internal/purchase/app/query/supplier_facts_test.go | keep | handler has logic (filter refusal, tenant guard, composing/sorting), not pure forwarding | -
internal/purchase/domain/bill/bill_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/bill/cancel_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/bill/charges_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/bill/events_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/company/businessday_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/company/gst_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/creditapplication/creditapplication_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/debitnote/debitnote_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/debitnote/events_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/docnumber/docnumber_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/goodsreceipt/cancel_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/goodsreceipt/events_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/goodsreceipt/goodsreceipt_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/jobwork/events_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/jobwork/jobwork_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/material/events_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/material/material_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/openingpayable/events_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/openingpayable/openingpayable_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/payment/events_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/payment/payment_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/purchaseorder/events_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/purchaseorder/purchaseorder_test.go | keep | added: cancel needs a reason (moved from app) | -
internal/purchase/domain/supplier/clashes_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/supplier/events_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/supplier/normalise_import_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/domain/supplier/supplier_test.go | keep | added: every missing licence is named (moved from app) | -
internal/purchase/domain/validate/validate_test.go | keep | domain unit: rules and corner cases | -
internal/purchase/integrationevents/arch_test.go | keep | wire contract: topics, mapping, module gates | -
internal/purchase/integrationevents/mapping_test.go | keep | wire contract: topics, mapping, module gates | -
internal/purchase/integrationevents/saga_events_test.go | delete (file) | registration, topics and JSON tag already gated; member id asserted in mapping_test | integrationevents arch_test.go, mapping_test.go; internal/architecture/testdata/released_events.txt (TestArch_ReleasedEventSchemasAreStable)
internal/purchase/adapters/bill_cancel_integration_test.go | keep (proofs added) | receipts released, payables drop (ports bill_cancel) | -
internal/purchase/adapters/bill_repository_pg_integration_test.go | keep (proofs added) | duplicate invoice; charges round trip (ports bill_charges) | -
internal/purchase/adapters/cancelled_payment_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/purchase_completeness_counts_pg_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/credit_applications_explain_integration_test.go | keep | query-plan gate on the real schema | -
internal/purchase/adapters/credit_applications_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/credit_reads_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/credit_reversal_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/debit_note_round_off_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/document_lists_integration_test.go | new | list filters, search, payment list sort/filter/cursor (replaces ports list_filters, _ListSearch, credit list) | -
internal/purchase/adapters/due_scan_jobwork_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/fixture_integration_test.go | keep | test support | -
internal/purchase/adapters/goods_receipt_cancel_integration_test.go | keep | real SQL / constraint / race proof; TheSameDeliveryIsBookedOnce raises goodsreceipt.ErrDuplicate from uq_purchase_grn_keys_live (sabotage-checked) | -
internal/purchase/adapters/import_credits_integration_test.go | keep (proofs added) | failed second batch, racing payment (ports import_credits) | -
internal/purchase/adapters/list_pages_explain_integration_test.go | keep | query-plan gate on the real schema | -
internal/purchase/adapters/list_status_filters_explain_integration_test.go | keep | query-plan gate on the real schema | -
internal/purchase/adapters/material_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/material_lock_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/money_lock_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/one_connection_pool_integration_test.go | new | ADR 0086 one-connection settle (replaces ports _SettleOnAOneConnectionPool) | -
internal/purchase/adapters/opening_payables_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/import_origin_fixtures_test.go | keep | test support | -
internal/purchase/adapters/payment_author_check_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/payment_search_scope_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/payment_snapshot_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/payments_list_explain_integration_test.go | keep | query-plan gate on the real schema | -
internal/purchase/adapters/paymentsqlgen/paymentsqlgen_test.go | keep | generator output matches the checked-in SQL | -
internal/purchase/adapters/purchase_policy_replica_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/purchase_saga_stall_explain_integration_test.go | keep | query-plan gate on the real schema | -
internal/purchase/adapters/purchase_saga_stall_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/saga_stall_pg_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/statement_business_day_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/supplier_bulk_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/supplier_facts_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/supplier_import_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/supplier_origin_integration_test.go | keep | real SQL / constraint / race proof; added: single Add and UpdateByID name the taken GSTIN, Add the taken source key (sabotage-checked) | -
internal/purchase/adapters/supplier_state_integration_test.go | keep | real SQL / constraint / race proof | -
internal/purchase/adapters/tenant_isolation_integration_test.go | new | cross-tenant read+update (replaces ports personas _CrossTenantIsNotFound) | -
internal/purchase/ports/bills_http_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/dto_conversions_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/credit_applications_http_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/errcodes_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/exporter_fakes_test.go | keep | test support | -
internal/purchase/ports/exportfiles/itc04_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/exports_http_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/http_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/import_http_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/itc04_export_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/payments_http_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/error_responses_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/subscribers/held_rows_released_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/subscribers/policy_changed_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/ports/subscribers/stock_outcomes_test.go | keep | ports-owned HTTP/CSV/subscriber logic | -
internal/purchase/service/component_test.go | new | 4 component tests: module app over fakes of its neighbours, real routes and subscribers | -
internal/purchase/ports/route_gates_http_test.go | new | each step needs its own permission and tier; money shown only to who reads it | -
internal/purchase/ports/export_http_test.go | delete | database test in ports | service TestComponent_ThePayablesFileHoldsWhatTheListShows; host export_audit_gate_test.go, export_audit_test.go (the audit row)
internal/purchase/ports/purchase_integration_test.go | delete | database journeys and refusals in ports | journeys: service component_test.go; list search: adapters document_lists_integration_test.go; one-connection pool: adapters one_connection_pool_integration_test.go; trader maker: ports error_responses_test.go, app post_goods_receipt_test.go; kind rules on edit: domain supplier, app purchase_order_commands_test.go; canonical body ids: ports payments_http_test.go, credit_applications_http_test.go
internal/purchase/ports/purchase_bill_cancel_integration_test.go | delete | database test in ports | adapters bill_cancel_integration_test.go; domain/bill cancel_test.go; ports payments_http_test.go; replay is the shared idempotency middleware
internal/purchase/ports/purchase_bill_charges_integration_test.go | delete | database test in ports | adapters bill_repository_pg_integration_test.go (charges round trip); domain/bill charges_test.go; ports http_test.go (computed total)
internal/purchase/ports/purchase_credit_integration_test.go | delete | database test in ports | domain creditapplication; adapters credit_applications, credit_reads, credit_reversal, cancelled_payment, document_lists; ports payments/credit/refusals tests; replay is the shared idempotency middleware
internal/purchase/ports/purchase_import_credits_integration_test.go | delete | database test in ports | app apply_import_credits_test.go, app/query import_credit_preview_test.go; adapters import_credits_integration_test.go (101 bills, race, failed second batch, author)
internal/purchase/ports/purchase_itc04_export_integration_test.go | delete | database test in ports | ports itc04_export_test.go, route_gates_http_test.go; host export_audit tests (one row, impersonation, operator scope)
internal/purchase/ports/purchase_list_filters_integration_test.go | delete | database test in ports | adapters document_lists_integration_test.go; ports http_test.go (invalid_filter)
internal/purchase/ports/purchase_personas_integration_test.go | delete | database test in ports | ports route_gates_http_test.go, identity seed role_catalog_test.go, adapters tenant_isolation_integration_test.go, ports convert/credit_applications tests (204 without read)
internal/purchase/ports/suppliers_bulk_integration_test.go | delete | database test in ports | service TestComponent_SuppliersAreImportedOnce; app import_suppliers_test.go (NUL rows held); common/bulkimport start_test.go (command id); ports route_gates_http_test.go (admin tier)
internal/purchase/ports/runtests_integration_test.go | delete | support for the removed database tests | -
internal/purchase/ports/testmain_runtests_test.go | delete | support for the removed database tests | -
internal/purchase/ports/testmain_test.go | keep | support; now only runs the tests | -
internal/identity/app/seed/role_catalog_test.go | keep (test added) | purchase separation of duties moved here from the ports personas test | -
internal/host/hosttest/purchase_bill_cancel.go | delete | helpers used only by the deleted ports tests | -
internal/host/hosttest/purchase_bill_charges.go | delete | helpers used only by the deleted ports tests | -
internal/host/hosttest/purchase.go | keep (pruned) | dead helpers removed; the rest is used by host saga or other modules tests | -
internal/host/hosttest/purchase_credit.go | keep (pruned) | dead helpers removed; the rest is used by host saga or other modules tests | -
internal/host/hosttest/purchase_import_credits.go | keep (pruned) | dead helpers removed; the rest is used by host saga or other modules tests | -
internal/host/hosttest/purchase_personas.go | keep (pruned) | dead helpers removed; the rest is used by host saga or other modules tests | -
internal/host/hosttest/suppliers_bulk.go | keep (pruned) | dead helpers removed; the rest is used by host saga or other modules tests | -
internal/purchase/purchasetest/ledger_probes.go | keep (pruned) | dead probes removed | -
internal/host/money_ids_v7_test.go | keep (changed) | now also scans */service/*.go, where the payment id generator moved | -
internal/host/*purchase*_integration_test.go (saga, receipt cancel) | keep | cross-module journeys through real bridges; not part of this module move | -
