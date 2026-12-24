# TDL ledger: orders ports (money)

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
