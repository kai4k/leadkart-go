# TDL ledger: orders (ADR 0062)

Verdicts per test file. Component level: internal/orders/service/component_test.go (new): quote to delivered and paid order, discount approval.

## orders: domain, integrationevents, ports (subscribers, unit)

- internal/orders/domain/advancerefund/advancerefund_test.go | keep | table-driven New/NewReversal/CheckNew rules + fake contract
- internal/orders/domain/approval/approval_test.go | keep | state rules; added New refusal + ParseKind table
- internal/orders/domain/approval/decide_test.go | keep | who may decide, ceiling and state rules
- internal/orders/domain/cancelsettlement/settlement_test.go | keep | table of settlement row rules and MoneyOf
- internal/orders/domain/cheque/cheque_test.go | keep | register, deposit dates, lifecycle, bounce, notice, dating rules
- internal/orders/domain/creditapplication/check_test.go | keep | line refusals and ordering
- internal/orders/domain/creditapplication/creditapplication_test.go | keep | batch/reversal rules + fake contract
- internal/orders/domain/depositslip/depositslip_test.go | keep | draft/deposit rules; added missing required facts and line refusals
- internal/orders/domain/documentnumber/documentnumber_test.go | keep | numbering rules
- internal/orders/domain/scheme/scheme_test.go | keep | offer rules; added New refusals and activate/deactivate/status
- internal/orders/domain/dispatchrequest/request_test.go | keep | transition and reason rules; added required-fact table
- internal/orders/domain/dispatchrequest/dispatchrequesttest/fake_repository_test.go | keep | fake fidelity: copies, rollback, no-change not persisted
- internal/orders/domain/creditnote/creditnote_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/creditnote/gst_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/creditnote/returns_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/customeraccount/account_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/customeraccount/terms_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/invoice/invoice_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/invoice/parties_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/invoicenumber/invoicenumber_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/openingreceivable/openingreceivable_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/order/advance_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/order/cancel_money_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/order/order_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/order/stock_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/order/token_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/payment/payment_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/quotation/pricing_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/quotation/quotation_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/quotation/tax_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/receipt/receipt_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/receipteffect/effect_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/receivable/alert_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/receivable/duedate_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/receivable/duestatus_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/targetplan/targetplan_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/tokenanswer/answer_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/writeoff/writeoff_test.go | keep | pure table/rule tests on the aggregate or its fake contract, no mocks
- internal/orders/domain/receipt/receipt_test.go (TestOrderChoicesFor) | new | OrderChoicesFor table (F10) had no domain proof
- internal/orders/integrationevents/arch_test.go | keep | catalogue/marker/alias/no-framework contract rules; no DB
- internal/orders/integrationevents/credit_events_test.go | keep | domain-event to wire mapping (own logic); no DB
- internal/orders/integrationevents/order_reopened_test.go | keep | domain-event to wire mapping (own logic); no DB
- internal/orders/integrationevents/mapping_unmapped_test.go | keep | unmapped-type panic rule; no DB
- internal/orders/integrationevents/saga_events_test.go | keep | published topic/wire-shape contract; no DB
- internal/orders/integrationevents/tenant_wire_test.go | keep | published topic/wire-shape contract; no DB
- internal/orders/ports/subscribers/cheque_token_test.go | keep | event mapping + NonRetryable classification
- internal/orders/ports/subscribers/consignment_saga_test.go | keep, trimmed | mapping/classification/redelivery kept; deleted AfterAutoInvoice (domain order AttachConsignment_OnlyLinksTheNote), Created_ReplayAcks (domain AttachConsignment_ReplayTolerant), Delivered_ReplayAcks (RedeliveryIsANoOp), NoReversalOutsideWindow (app settle_order_cancellation_test "no invoice, no note"); note minting/replay moved to app/command/settle_order_cancellation_test.go
- internal/orders/app/command/settle_order_cancellation_test.go | new | invoiced cancel issues one cancellation note for the grand total; redelivery none
- internal/orders/ports/subscribers/dispatch_saga_test.go | keep | each event field mapped to its command
- internal/orders/ports/subscribers/held_rows_released_test.go | keep | kind filter, chunk id on redelivery, retry classification
- internal/orders/ports/subscribers/policy_changed_test.go | keep | replica apply, tenant mismatch refusal, handler names
- internal/orders/ports/subscribers/receipt_cancelled_test.go | keep | event mapping + dead-letter classification
- internal/orders/ports/subscribers/stock_released_test.go | keep, trimmed | ack/NonRetryable classification; deleted ConsignmentSaga_NeverInvoices (consignment_saga_test CreatedOnlyLinks + Delivered_ForAnOrderThatNeverLeft)
- internal/orders/ports/subscribers/token_saga_test.go | keep | mapping, operator issuer pair, ReplaySafe registration
- internal/orders/ports/approvals_http_test.go | keep | error to problem mapping
- internal/orders/ports/approvals_list_http_test.go | keep | query-string parsing
- internal/orders/ports/bulk_approvals_http_test.go | keep | error/answer mapping
- internal/orders/ports/cheques_http_test.go | keep | error to problem mapping
- internal/orders/ports/cheques_list_http_test.go | keep | parsing (DueBy/DatedAfter also in app/query/cheques_test.go)
- internal/orders/ports/credit_applications_http_test.go | keep | route permission gates, 400/404 mapping, wire shape
- internal/orders/ports/customer_accounts_list_http_test.go | keep | parsing
- internal/orders/ports/dto_test.go | keep | wire contract
- internal/orders/ports/exports_http_test.go | keep | export parser reuse, page walking, download lead-scope recheck
- internal/orders/ports/helpers_test.go | keep | error/DTO mapping, path id parsers
- internal/orders/ports/http_test.go | keep | strict body and id parsing, refusal mapping, ADR 0074/0075 answers (rules in app/command/quotation_commands_test.go)
- internal/orders/ports/import_http_test.go | keep, added | added TestOrdersHTTP_RetryRoutesNeedCustomersImport (gate that the deleted retry tests exercised)
- internal/orders/ports/import_retry_http_test.go | delete | whole handler over fakes: retry rules in app/command/import_customer_accounts_test.go and import_opening_receivables_test.go; wire mapping in internal/common/bulkimporthttp/retry_test.go; the port is one-line glue
- internal/orders/ports/invoices_http_test.go | keep | parsing
- internal/orders/ports/list_http_test.go | keep | parsing
- internal/orders/ports/opening_receivables_http_test.go | keep | ADR 0074 204 response policy
- internal/orders/ports/receipts_http_test.go | keep, trimmed | deleted RetiredRoutesAreGone (hand full/token refused: domain/payment TestPayment_HandFullAndTokenAreRetired) and ReceiptRouteRefusesOrderTransfer (app/command/record_receipt_test.go ErrTransferBySettlementOnly; mapping in MapCreditWrite table)
- internal/orders/ports/receivables_list_http_test.go | keep | parsing
- internal/orders/ports/route_spec_arch_test.go | keep | route/openapi contract gate
- internal/orders/ports/sales_list_http_test.go | keep | parsing
- internal/orders/ports/stalled_registry_test.go | keep | registry drift gate; WARNING reads orders_credit_integration_test.go for scenarios, must be repointed when that file is removed
- internal/orders/ports/targets_http_test.go | keep | error/cursor mapping incl. other-tenant cursor
- internal/orders/ports/export_http_test.go | out of scope (integration tag) | FLAG: imports internal/host/bridges; belongs to the integration-test removal
- internal/orders/domain/approval/decide_test.go | new (added by another worker during this run) | keep: caller facts carried onto the decider

## TDL ledger: internal/orders/app

One line per test file: verdict, reason, and where a removed check is proven now.

- command/apply_policy_test.go: keep (trimmed): refusals and store failure are the handler's. Replay/reorder case removed (it tested the test's own version guard); proven by adapters TestPolicyReplica_StoresOnlyNewerVersions.
- command/fill_opening_receivable_number_test.go: delete: glue (load, FillNumber, save). Proven by domain/openingreceivable TestFillNumber_FillsABillsMissingNumberOnce and adapters TestOpeningReceivables_ABillWithoutANumberIsFilledOnce.
- command/import_fakes_test.go: keep: fakes only.
- command/seed_order_helpers_test.go: keep: helpers only.
- command/advance_test.go: keep (trimmed): handler reads token money, permission and money lock. Removed any-amount (common/commercepolicy TestAdvanceRequired, domain/order advance tests), credit-hold duplicate, and the case that tested the token fake (adapters TestOrderMoney_LiveTokenPaise).
- command/apply_credit_test.go: keep (trimmed): lock, lead scope, refusal order, neighbour reads. Removed pure rules proven by domain/creditapplication TestNewBatch_Invariants and check_test.go (TestCheckLines_*, including SourceRefusalsComeBeforeAnyLine).
- command/apply_import_credits_test.go: keep (trimmed): per-customer transaction, lock, lead scope, one customer failing. Removed the loop, budget, cancel, moved/new/gone customer and business-day cases: common/settlement apply_test.go (TestApplyImport_*, TestPlanParty_*) and TestProposeImport_ADocumentAfterTheBusinessDayIsLeftOut.
- command/approval_commands_test.go: keep (trimmed): bulk loop, product-master snapshot, typed-rate wiring, conversion vs approval requests, decide paths, write-off paths, gate met/refused. Removed rule cases, proven by domain/approval TestMayDecide/TestMayView/TestNew_*/TestDecisionFacts_DeciderCarriesTheCaller (new), domain/quotation TestPriceLine*/TestDiscountPolicy, domain/writeoff TestCheckWithinOutstanding, app/query TestDispatchGate. "One pending request per quotation" stays here: no adapter test proves the unique index (unproven at adapter level).
- command/cancel_receipt_test.go: keep (trimmed): input checks, lock re-reads, choice mapping, saga step paths, resend. Removed: choice rows proven by domain/receipt TestOrderChoicesFor; keep-states by domain/order TestOrder_KeepWithoutToken; freed money by TestFreedMoney/TestRefundableOf; duplicate branch cases; duplicated shared-input cases (tabled once on receipt cancel); InvoicedTokenOwesAgain merged into AppliedToken.
- command/cheque_commands_test.go: keep (trimmed): deleted clearance-writes (merged into paid-events test), balance-bounce keeps state (that test's "no order event" assert), record rules (duplicate: adapters/cheques_integration_test; not due: domain/cheque TestDeposit_DateRules; unknown order merged into the cancelled-order test), cleared-line-fixed assert (domain/cheque TestAllocate_AfterClearanceOnlyTheRest), credit-note boundaries (domain/creditnote CheckWithinInvoice table), unknown invoice and reads-once (glue/implementation), hand token/full (domain/payment TestPayment_HandFullAndTokenAreRetired).
- command/cheque_token_test.go: keep (trimmed): take/return choose between paths; deleted cancelled-order no-op (same guard as the confirmed-order case) and unknown order (forwarding).
- command/deposit_slip_commands_test.go: keep (trimmed): deleted second deposit / edit after deposit / empty slip (domain/depositslip TestSlip_DraftThenDeposited), bounce charge needs an order (domain/cheque TestBounce_ChargeIsFixedOnAnOrder), post-dated (domain/cheque TestDeposit_DateRules), unknown bank/cheque/slip (forwarding).
- command/dispatch_saga_test.go: keep (trimmed): start/confirm/reverse orchestrate and send answers. Deleted unknown attempt (forwarding), confirm-after-reverse (same settled-ledger branch as the confirm redelivery), lock-count test (implementation detail), packed and dispatched rows (same branch as confirmed and dispatching).
- command/import_customer_accounts_test.go: keep (trimmed): deleted strict-decode test (framework/type shape), command id required (common/bulkimport start_test, chunk_test), retry refusals and release fail-closed (common/bulkimport held_test).
- command/import_opening_receivables_test.go: keep (trimmed; row parsing rules live in app, no domain function): deleted strict decode (framework), command id (bulkimport start_test), difference needs no number (domain TestNew_ADifferenceNeedsNone), forged/unposted claims (bulkimport TestTaken_FirstIsTheEarlierChunksRow), on-account repeat across chunks (same wiring as ABillAnEarlierChunkTook), TestSetCustomerAccount (glue; domain TestChange, adapters customer_accounts_integration_test.go:75), 3 gate rows (domain TestEvaluate_*).
- command/invoice_commands_test.go keep (trimmed): PackOrder_RefusesUntilHeld called the aggregate only -> moved to domain/order/stock_test.go; RetryReservation is a glue handler -> domain/order/stock_test.go TestOrder_RetryReservation. AutoInvoice_AcksStockNotHeld is really a ports/subscribers test (ports/ not edited here; should move there)
- command/money_lock_test.go keep: lock order, lock-not-the-order and published event are handler orchestration
- command/opening_creditnote_commands_test.go keep: sent event, billed-not-open cap passed to the domain check, ErrOpeningNotBill (rule lives in app)
- command/order_commands_test.go keep (trimmed): parcel rule rows -> common/parcel TestValidate (one refusal row kept here); company-without-state -> domain/quotation TestCheckInvoiceParties; batch-without-number is the same path as without-MRP; plain happy issue is TestInvoiceOrder_LinesCarryTheirBatches
- app/command/quotation_commands_test.go | keep (trimmed) | keep: number sequences + failed allocation, GST states read at create/revise and copied to order/invoice, revise customer check, seller credit, credit note event. Deleted: constructor-panic tests (wiring); multi-handler lifecycle (due date/number -> order_commands_test TestIssueInvoice_DueOnIsTheBusinessDatePlusTheTerms; packed CustomerLeadID -> TestPackOrder_NamesTheOperatorPerson); cancel (cancel_receipt_test); mint credit note (PublishesCreditNoteIssued); record payment (cheque_commands_test; duplicate ref: adapters/repositories_integration_test.go); no state/GSTIN -> domain/quotation TestQuoteBasis; no HSN -> TestPriceLine_MissingHSNNamesTheProduct; 40% slab -> TestLineItem_RateIsAGSTSlab
- command/receivable_commands_test.go — keep (trimmed): history written, refusal writes nothing, not found, reminder saved. Deleted missing-reason and unknown-channel cases: domain/receivable TestCheckDueDateChange, TestCheckReminder. fakeLedger stays (app projection port, no domain fake).
- command/record_receipt_test.go — keep (trimmed): lock/number/write ordering and what is saved. Deleted cheque/transfer and receipt-field refusal table: domain/receipt TestReceipt_CheckNewRefusesWhatNewRefuses; one case stays for check-before-lock.
- command/refund_advance_test.go — keep (trimmed): what is saved, lock, no number on refusal, date rules held in app code, re-read under lock. Deleted held-receipt refusal (domain/receipt TestReceipt_PendingOrHeldIsNoSourceAndNoRefund), bad method (domain/advancerefund TestAdvanceRefund_CheckNewRefusesWhatNewRefuses), already-reversed/not-reversible/reversal shape (domain/advancerefund TestAdvanceRefund_NewReversal).
- command/reverse_credit_application_test.go — keep (trimmed): both sides put back, not found before lock, re-read under lock. Deleted refusal table: domain/creditapplication TestNewReversal_Shape.
- command/scheme_commands_test.go — keep (trimmed): create reads catalogue and saves; schemes on quotation lines (app rules in applySchemes). Deleted update/activate glue: domain/scheme TestChange, TestTurnOffAndOn.
- command/stock_answers_test.go — keep (trimmed): allocations written with held, not on stale. Deleted redelivery case (same app branch as stale; domain/order TestOrder_StockStateFollowsItsRequest).
- command/stock_released_test.go — keep (trimmed): rig, confirm sends the order's request id, ErrNothingPending mapping. Release wait/stale/redelivery and resend: domain/order order_test.go (reopen/release cases, TestOrder_ResendStockRelease); StockReleasedHandler is glue; reopen event path in cancel_receipt_test.
- internal/orders/app/command/settle_order_cancellation_test.go — keep (trimmed): settle/resend paths, author, stored request, redelivery. Deleted the 4-case confirm table and its fake-book rule: token liveness is proven by adapters/confirm_token_integration_test.go (real books); the confirm refusal kept as one case in advance_test.go.
- internal/orders/app/command/targets_test.go — keep (trimmed): reach/self/locked/reason/limits are app-code rules, transaction and conflict mapping are orchestration. Deleted rows bad month (targetplan TestParsePeriod), U+0000 reason (TestSet_TheEventAndTheReason), stale version row (same file, ALostFirstSave/SavesAndIsIdempotent).
- internal/orders/app/command/token_saga_test.go | keep (trimmed) | record/accept/hold/release/apply/resend/dismiss orchestration: locks, answers sent, redelivery, saved state; deleted the short dismiss-reason case, proven by domain/receipteffect TestDismiss
- internal/orders/app/jobs/receivable_scan_test.go | keep (trimmed) | scanner pages, picks event, stamps; deleted PaidAndFarOff (paid and far-off rows already asserted by the OpeningReceivable and OneAlertPerTier tests); ScanSchedule.Next lives only in app
- query/lead_of_order_test.go | delete | forwarding query (glue).
- query/policy_test.go | delete | forwarding query (glue); failingPolicy moved to number_series_test.go.
- query/receivable_test.go | keep | chooses between paths (no invoice / no row).
- query/customer_statement_test.go | keep | running balance and range rules computed in app.
- query/dispatch_gate_test.go | keep | table over a pure rule that lives in app.
- query/number_series_test.go | keep | policy -> financial year -> reader orchestration.
- query/pricing_rules_test.go | keep | limit/cap computed in app.
- query/order_held_money_test.go | keep | orchestration and state path.
- query/deposit_slips_test.go | keep (trimmed) | cursor bound to tenant; deleted unknown-slip forwarding error case (glue).
- query/cheques_test.go | keep | view -> state/date/sort filter sent to the reader, decided in app.
- query/nearest_approver_test.go | keep (trimmed) | builds chain and tier for the domain rule; deleted SkipsHolders case, proven by domain/approval TestNearestApprover_StrictlySeniorAndNeverTheRequester.
- query/schemes_test.go | keep | customer scope (permission) proof, decided in app.
- query/stall_cause_test.go | keep | stalled computed by the handler's clock.
- query/customer_accounts_test.go | keep | lead scope and effective terms decided in app; member-name fill.
- query/credit_scope_test.go | keep | permission/opacity proof, decided in app.
- query/customer_credits_test.go | keep | ordering, sum, business day and scope decided in app.
- query/order_cancellation_test.go | keep | handler chooses pending/stalled/settled/failed and reads aftermath.
- query/opening_receivables_test.go | keep | status, ageing and scope computed in app.
- query/import_credit_preview_test.go | keep (trimmed) | names, mapping and lead restriction; deleted unknown-import forwarding case; CreditWithoutBills and ADocumentAfterTheBusinessDay proven by common/settlement TestProposeImport_CreditWithoutBillsStaysLeft / _ADocumentAfterTheBusinessDayIsLeftOut.
- query/invoices_test.go | keep | status, filters, business days and scope computed in app.
- query/credit_notes_test.go | keep | lead scope (permission) and empty-list path.
- query/receivables_test.go | keep | status/ageing on business date, filter ranges, scope (permission) and missing filter all computed in app.
- query/list_test.go | keep (trimmed) | keeps peek+cursor, empty list, placed business days; deleted tenant-guard, reader-error and filter-forwarding cases (glue) and page-size clamp (common/pagination ClampPageSize).
- query/credit_applications_test.go | keep | filter choice, per-kind customer probe (opacity/permission) and one-read numbering, all in app; uses aggregate fakes.
- query/order_token_test.go | keep | handler reads four repositories and derives token/stall/applied state; uses aggregate fakes.
- query/approvals_test.go | keep | handler reads policy and subtree, picks box, narrows requesters and business days, mints per-box cursor; other cursor-key cases are app logic.
- query/targets_test.go | keep | tree roll-up, scope/reach selection, business month and to-set count computed in app.
- query/customers_test.go | keep (1 merged) | batched name read, directory failure, scoped/unscoped search choice and cap are handler orchestration; no-search case folded into the one-read test.
- query/queries_test.go | keep, 1 deleted | scope/stock-read composition is handler work; QuotationView totals case was a projection of quotation.ComputeTotals, proven in domain/quotation/tax_test.go TestComputeTotals.
- query/receipts_test.go | keep, 2 deleted/merged | stall, scope, search cap, cursor, cancel offer are handler composition; effects never-nil query is forwarding glue; order-number assertion moved into TestGetReceipt_OrderEffect.
- command/settle_order_cancellation_note_test.go | keep | appeared during the run, not written by this audit (likely the parallel ports migration); settle handler issues one note, redelivery none: orchestration.

## TDL ledger: orders adapters

Paths are under internal/orders/adapters/. Verdicts per ADR 0062.

- fixture_integration_test.go: keep. TestMain and shared pool
- export_test.go: keep. param builders and hooks for plan-gate and money-lock tests
- izfixtures_integration_test.go: keep. shared DB test helpers
- apply_credit_integration_test.go: keep. real-DB atomicity: number rollback, money-lock races, query counts, receivable SQL
- approvals_explain_integration_test.go: keep. index plan gates
- batch_allocations_integration_test.go: keep. supersede SQL, grant refusal, rollback, partial index
- business_day_integration_test.go: keep. SQL business-day conversion
- cancel_settlement_integration_test.go: keep. settlement writes, locks and rows on the real DB; app tests cover only the event-handling branches
- cheques_integration_test.go: keep. cheque SQL, unique indexes, rollback, keyset, tenant isolation
- cheque_sorts_explain_integration_test.go: keep. sort index plan gates
- completeness_counts_pg_integration_test.go: keep. SQL mirror of domain MissingFields
- confirm_advance_integration_test.go: keep. LiveTokenPaise SQL and receipt row-lock race
- confirm_token_integration_test.go: keep. live-token SQL judged on real books
- credit_applications_integration_test.go: keep. refresh SQL, locks, unique reversal key, query counts, plan gate
- credit_notes_explain_integration_test.go: keep. index plan gate
- credit_note_integration_test.go: keep. round trip, unique index sentinel, gapless rollback
- credit_reads_integration_test.go: keep. SQL list and cursor reads
- credit_reads_explain_integration_test.go: keep. index plan gates
- customer_accounts_integration_test.go: keep, 1 test deleted. SQL reads, races, plan gates, import writes. Deleted TestConfirmOrder_OverdueHoldCountsCreditToApply: rule in domain/customeraccount TestEvaluate_OverdueHeldOnlyBeyondTheCreditToApply and TestEvaluate_LimitIsJudgedNet; SQL in TestCustomerExposure_NetsTheCreditToApplyAndTheHeldTokens
- deposit_slips_integration_test.go: keep. one-open-slip partial unique index, slip-is-one-transaction rollback, list SQL, plan gates, tenant isolation
- dispatch_requests_rls_integration_test.go: keep. row level security under the app role
- dispatch_request_repository_pg_integration_test.go: keep. JSONB round trip, PK conflict, atomic start, state CHECKs
- document_number_allocator_integration_test.go: keep. counter SQL, kind CHECK, rollback gap-freeness, race
- export_counts_explain_integration_test.go: keep. index plan gate
- gate_facts_integration_test.go: keep. GateFacts SQL (advance paid, invoice owed, cheque shares, bounce) read through the query on real books; money-lock race
- home_cheques_integration_test.go: keep. plan gates and Home cheque SQL counts
- home_facts_integration_test.go: keep. Home SQL: scope and tenant filters, business-day bucketing, receipts union, plan gate
- home_facts_pg_test.go: keep. credit reader's own guard: exactly one filter picks the statement
- import_credits_integration_test.go: keep. import reader SQL: import/tenant scoping, not-found, plan gate under custom and generic plans
- import_integration_test.go: keep. concurrent commits race the unique source key, natural-key conflict rolls the chunk back whole: DB-only proofs through the handler
- invoice_list_explain_integration_test.go: keep. plan gate per list shape and the open/overdue receivable join (SQL-only rule)
- invoice_number_allocator_concurrency_integration_test.go: keep. gapless counter under row lock and prefix read after the lock: races
- invoice_number_allocator_integration_test.go: keep. counter per tenant/FY/kind, rollback gapless, stored offset and prefixes read by SQL, needs-tx guard
- list_explain_integration_test.go: keep. plan gates of the order and quotation lists and the custom-plan setting
- list_reader_integration_test.go: keep. list SQL filters, keyset, tenant isolation, lead-of-order under RLS
- mint_credit_note_pool_saturation_integration_test.go: keep. mint uses one pooled connection: only a real pool proves it
- money_lock_integration_test.go: keep. money-lock and order-lock races, lock check, invoice receivable and exposure SQL; TestCustomerExposure_AwaitingReceivableIsNetOfItsHeldToken merged into ..._CountsAnInvoiceAwaitingItsReceivable (same seed and assertion, its CreditToApply check moved there)
- number_series_reader_integration_test.go: keep. last serial and printed prefixes by company, series and year: SQL
- opening_receivables_integration_test.go: keep. openings in the projection, ageing, balances, exposure, natural and source key uniqueness, RLS: SQL
- order_numbers_integration_test.go: keep. number batch read tenant-scoped, primary-key plan gate
- order_sorts_integration_test.go: keep. each sort and filter agrees with paging: SQL
- payments_fk_integration_test.go: keep. schema foreign key
- policy_replica_integration_test.go: keep. version guard upsert, RLS, caller-transaction read: SQL
- order_sorts_explain_integration_test.go: keep. index plan gate
- quotation_sorts_explain_integration_test.go: keep. index plan gate
- quotation_sorts_integration_test.go: keep. sort, keyset paging and filter SQL
- quotation_update_integration_test.go: keep. revision and terminal-state persistence round trip, missing row
- receiptsqlgen/receiptsqlgen_test.go: keep. generated SQL drift guard, no database
- receipts_integration_test.go: keep. round trips, money-lock refusals, unique/author constraints, earmark index, list status SQL
- receipt_author_check_integration_test.go: keep. CHECK constraint
- receipt_cancel_integration_test.go: keep (2 tests deleted). races, rollback and read SQL kept. OrderMovedOn-on-real-books deleted: rule in app/command/cancel_receipt_test.go TestCancelReceipt_OrderMovedOnRecordsFailedEffect, failed-effect persistence in TestReceiptOrderEffectRepo_RoundTrip. AppliedStepIsRefusedByTheDomain deleted: domain/receipteffect/effect_test.go (ErrNothingToDismiss)
- receipt_reads_explain_integration_test.go: keep. index plan gate
- receipt_scope_strategy_integration_test.go: keep. SQL read strategy and paging completeness of the reader
- receipt_search_scope_integration_test.go: keep. filter before LIMIT: SQL
- receipt_snapshot_integration_test.go: keep. one REPEATABLE READ snapshot across two statements
- receipt_walk_paging_integration_test.go: keep. shared paging helper, no tests
- receipt_wide_scope_integration_test.go: keep. scope residual SQL answers exactly its receipts
- receivables_integration_test.go: keep. receivable sum SQL and order row-lock strength
- receivables_reader_pg_test.go: keep. adapter guard before SQL and every list filter field bound (no database)
- receivable_scan_integration_test.go: keep. stamp plus outbox in one transaction, scan SQL, index plan
- receivable_sorts_explain_integration_test.go: keep. sort/filter SQL and index plan gate
- receivable_writeoffs_integration_test.go: keep. stored receivable sum SQL across money kinds, tenant isolation
- receivables_store_integration_test.go: keep. list keyset, extend, reminder log, plan gate
- repositories_integration_test.go: keep. quotation, order, GST, invoice and payment round trips, duplicate sentinels, unknown order
- saga_stall_integration_test.go: keep. StallCounters SQL cutoff
- targets_integration_test.go: keep. sales ledger SQL, version conflict, history, tenant isolation, rollback across months, lock order race
- token_saga_integration_test.go: keep. real-books token flows: earmark writes, unique token answer, settlement, applied-once

## TDL ledger: orders ports (money)

Paths are under internal/orders/ unless they start with a module name. All were database journeys in ports/; their route wiring is left to the component tests in service/ and Playwright.

- ports/orders_credit_integration_test.go: delete. apply/refund/cancel/reverse rules in app/command (apply_credit, refund_advance, cancel_receipt, reverse_credit_application, record_receipt); stall causes marked in app/command and domain/order tests (ports/stalled_registry_test.go reads them); SQL, scope, sorts and cursor in adapters (apply_credit, receipts, receipt_*, credit_reads); 403/404 moved to ports/receipts_http_test.go and ports/credit_scope_test.go; replay is idempotency middleware
- ports/orders_credit_sale_integration_test.go: delete. domain/order/advance_test.go, app/command/advance_test.go, adapters/confirm_advance
- ports/orders_credit_hold_integration_test.go: delete. app/command/advance_test.go credit hold, ports/helpers_test.go mapping
- ports/orders_token_integration_test.go: delete. app/command/token_saga_test.go, adapters/token_saga and confirm_token, app/query (order_token, credit, receivable)
- ports/orders_import_credits_integration_test.go: delete. app/command/apply_import_credits_test.go (batches, scope, moved customer, partial failure), app/query/import_credit_preview_test.go, adapters/import_credits and money_lock
- ports/orders_cancel_money_integration_test.go: delete. domain/order/cancel_money_test.go, domain/cancelsettlement, app/command/settle_order_cancellation_test.go, adapters/cancel_settlement
- ports/orders_returns_integration_test.go: delete. domain/creditnote/returns_test.go, app/command/cheque_commands_test.go (return before dispatch, moved), inventory/app/command/receive_customer_return_test.go
- ports/orders_reopen_integration_test.go: delete. dispatch/adapters/order_reopen_integration_test.go, dispatch consignmentnote domain
- ports/cheques_integration_test.go: delete. domain/cheque, app/command (cheque_commands, cheque_token), adapters/cheques, ports/cheques_http_test.go
- ports/orders_deposit_slips_list_integration_test.go: delete. list SQL in adapters/deposit_slips; query refusals moved to ports/deposit_slips_list_http_test.go
- ports/receivables_integration_test.go: delete. domain/receivable, app/command/receivable_commands_test.go, adapters/receivables*, ports/receivables_list_http_test.go
- ports/receivables_review_integration_test.go: delete. app/query (receivables, credit_scope), app/command receivable and cheque tests (future paid-on moved there), adapters/receivables_store
- ports/receivables_round3_integration_test.go: delete. app/command/deposit_slip_commands_test.go, adapters/customer_accounts and deposit_slips, app/query/customer_accounts_test.go, companysettings bank account masking
- ports/opening_bill_number_integration_test.go: delete. adapters/opening_receivables, purchase/adapters/opening_payables_integration_test.go
- ports/opening_receivables_bulk_integration_test.go: delete. app/command/import_opening_receivables_test.go
- ports/payment_unknown_order_integration_test.go: delete. app/command/cheque_commands_test.go (unknown and foreign order)
- ports/customer_statement_integration_test.go: move. closing-equals-dues to adapters/customer_statement_pg_integration_test.go; unknown lead and peer scope to app/query/customer_statement_test.go
- ports/orders_advance_integration_test.go: delete. domain/order/advance_test.go; 409 body moved to ports/helpers_test.go

internal/orders/ports/approvals_integration_test.go: move. Database test in ports (ADR 0062); proven by approval adapter test (incl. ErrAlreadyPending, tenant), write-off adapter test, TestOrdersHTTP_ApprovalRoutePermissions, domain/quotation/pricing_test.go, app/command/approval_commands_test.go, app/query/approvals_test.go.
internal/orders/ports/bulk_approvals_integration_test.go: delete. Database test in ports (ADR 0062); proven by ports/bulk_approvals_http_test.go, app/command/approval_commands_test.go, approval adapter test.
internal/orders/ports/orders_approvals_list_integration_test.go: move. Database test in ports (ADR 0062); proven by approval_repository_pg_integration_test.go ListByFilter, app/query/approvals_test.go.
internal/orders/ports/customer_accounts_filters_integration_test.go: delete. Database test in ports (ADR 0062); proven by adapters/customer_accounts_integration_test.go, app/query/customers_test.go, ports/customer_accounts_list_http_test.go.
internal/orders/ports/invoice_missing_field_integration_test.go: delete. Database test in ports (ADR 0062); proven by TestIssueInvoice_CompanyWithoutGSTIN/_BuyerWithoutState, domain/quotation TestCheckInvoiceParties.
internal/orders/ports/mutation_dto_modules_integration_test.go: delete. Database test in ports (ADR 0062); proven by common/httpanswer/answer_test.go (204 without read), ports/http_test.go of orders and tasks.
internal/orders/ports/orders_customer_numbers_integration_test.go: delete. Database test in ports (ADR 0062); proven by domain/documentnumber tests, app/query/customers_test.go, ports list parser tests.
internal/orders/ports/orders_dispatch_gate_integration_test.go: delete. Database test in ports (ADR 0062); proven by TestStartDispatch_TheCompanysGate, approval_commands_test.go payment_gate_not_met.
internal/orders/ports/export_http_test.go: delete. Database test in ports (ADR 0062); proven by ports/exports_http_test.go, host/export_audit_test.go, host/export_audit_gate_test.go, app/query scope tests.
internal/orders/ports/orders_invoices_list_integration_test.go: move. Database test in ports (ADR 0062); proven by invoice_list_reader_pg and invoice_repository_pg adapter tests, app/query/invoices_test.go, ports parser and route-permission tests.
internal/orders/ports/orders_list_integration_test.go: delete. Database test in ports (ADR 0062); proven by adapters/list_reader_integration_test.go, app/query/list_test.go, ports/sales_list_http_test.go, common/pagination tests.
internal/orders/ports/orders_list_w3_integration_test.go: move. Database test in ports (ADR 0062); proven by adapter order/quotation sort tests, TestSalesReaders_NeedsApprovalAndStockShortFilters, TestLists_OwnerAndTeamStayInsideTheScope, pagination cursor tests.
internal/orders/ports/orders_quotations_list_integration_test.go: move. Database test in ports (ADR 0062); proven by same as orders_list_w3.
internal/orders/ports/orders_sales_gst_integration_test.go: delete. Database test in ports (ADR 0062); proven by app TestSalesGST_*, domain/quotation tax and pricing tests, TestOrdersHTTP_TheSupplyPartiesAreNamed and _MissingFieldProblem.
internal/orders/ports/orders_scope_integration_test.go: move. Database test in ports (ADR 0062); proven by common/authn TestResolveLeadScope, identity reporting-tree adapter test, TestOrderAndQuotationScope_AreTheirOwnPermissions, app/query/queries_test.go.
internal/orders/ports/orders_view_sorts_integration_test.go: move. Database test in ports (ADR 0062); proven by TestChequeRepository_ListFiltersAndSorts, ports/cheques_list_http_test.go, common/listquery/sort_test.go.
internal/orders/ports/orders_stock_held_integration_test.go: delete. Database test in ports (ADR 0062); proven by domain/order/stock_test.go, TestWriteStockRefusal_PackAndRetryCodes, app/command/invoice_commands_test.go; event wiring belongs to the component test.
internal/orders/ports/orders_stock_state_integration_test.go: delete. Database test in ports (ADR 0062); proven by app/command/stock_answers_test.go, domain/order/stock_test.go; event wiring belongs to the component test.
internal/orders/ports/orders_write_scope_integration_test.go: move. Database test in ports (ADR 0062); proven by TestOrdersHTTP_WritesOutsideTheLeadScopeAreNotFound, TestOrdersHTTP_ListRoutePermissions, identity/app/seed/role_catalog_test.go.
internal/orders/ports/sales_targets_integration_test.go: move. Database test in ports (ADR 0062); proven by app command/query targets tests (incl. TestGetTargetHistory_OutsideTheScopeIsNotFound), domain/targetplan, adapters/targets_integration_test.go (tenant trail, booked basis), ports/targets_http_test.go (problems, routes, TargetReach), common/httpanswer (204 without read).
internal/orders/ports/runtests_integration_test.go: delete. Database test in ports (ADR 0062); proven by no database tests left in ports; testmain_runtests_test.go removed with it and testmain_test.go runs m.Run.
internal/host/orders_flow_integration_test.go: delete. End-to-end journey; rules proven by domain/order and app/command order, invoice and credit note tests, adapters/repositories_integration_test.go (one invoice per order), TestGetCreditNote (scope); the journey belongs to the component test and leadkart-web Playwright.
internal/host/order_pack_expiry_integration_test.go: move. Pack and invoice refusal in app/command/order_commands_test.go (incl. TestInvoiceOrder_JudgesExpiryAfterTheOrderLock), TestAutoInvoice_ExpiredHeldStockIsRefusedWithoutRetry, app/command/dispatch_saga_test.go (order_not_invoiced).
