# inventory/ports, service and host test ledger

Domain, app and adapter files: inventory_unit_test_ledger.md and inventory_adapters_test_ledger.md.
Proof paths below are under internal/inventory unless they start with another module.

## ports, unit: keep (own logic of the HTTP layer and subscribers)

batch_register_http_test.go, bulk_products_http_test.go, exports_http_test.go, field_errors_test.go,
http_corrections_test.go, http_test.go, import_http_test.go, movement_register_http_test.go,
product_list_http_test.go, route_spec_arch_test.go, strict_body_test.go, all 7 files in ports/subscribers.

- ports/testmain_test.go: keep, without the database runner.
- ports/testmain_runtests_test.go, ports/runtests_integration_test.go: delete. No database tests left in ports.

## ports, database: deleted

- batch_fill_integration_test.go: delete. app/command/fill_batch_test.go, adapters/import_gaps_pins_integration_test.go.
- catalog_bulk_integration_test.go: delete. app/command/import_{products,batches}_test.go, adapters/{catalog_import,import}_integration_test.go. Not re-proven: X-Command-Id replay over HTTP and the operator's name in the ledger.
- drug_schedule_integration_test.go: delete. Class list and mode: companysettings/app/command/schedule_classes_test.go, common/commercepolicy/scheduleclass_test.go. Product rules: domain/product/catalogue_test.go. tax.manage on writes: companysettings/ports/http_test.go TestScheduleClassWritesNeedTheTaxManagePermission (new; sabotage-checked).
- export_http_test.go: delete. ports/exports_http_test.go, adapters filter and sort tests.
- inventory_batch_register_integration_test.go: delete. app/query/batch_register_test.go, adapters/batch_register*_integration_test.go, ports/batch_register_http_test.go.
- inventory_bulk_products_integration_test.go: delete. app/command/bulk_product_state_test.go, ports/bulk_products_http_test.go.
- inventory_contract_batch_stock_integration_test.go: delete. app/command/add_batch_test.go, adapters/inventory_flow_integration_test.go.
- inventory_contract_form_integration_test.go: delete. domain/product tests, adapters/product_category_reader_integration_test.go.
- inventory_contract_stock_integration_test.go: delete. adapters/{product_list_filters,stock_facts}_integration_test.go.
- inventory_corrections_integration_test.go: delete. domain/{batch,product}/correction_test.go, app/command/correct_batch_test.go.
- inventory_expiry_integration_test.go: delete. domain/batch/{batch,sale_window}_test.go, app/command/log_stock_movement_test.go, ports/strict_body_test.go.
- inventory_ledger_adjust_heldback_integration_test.go: delete. domain/batch/direction_test.go, adapters/product_reader_integration_test.go.
- inventory_movement_register_integration_test.go: delete. app/query/movement_register_test.go, adapters/movement_register*_integration_test.go.
- inventory_purchase_price_integration_test.go: delete. ports/{http,product_list_http,exports_http}_test.go.
- inventory_view_sorts_integration_test.go: delete. adapters/product_sorts*_integration_test.go.
- maker_relink_integration_test.go: delete. app/command/link_makers_test.go, adapters/pending_maker_integration_test.go, cmd/worker/main_test.go (registration).
- page_size_integration_test.go: delete. common/pagination/pagination_test.go (the shared parser).
- stock_change_integration_test.go: delete. domain/stockchange, app/command/stock_changes_test.go, adapters/stock_change_count_integration_test.go, service/component_test.go.
- stock_count_integration_test.go: delete. domain/stockcount, app/command/stock_counts_test.go, adapters/stock_change_count_integration_test.go, service/component_test.go.

## service: new

- service/component_test.go: write-off approval, stock count, order hold and release, through routes and subscribers with fake neighbours.

## host, hosttest, cmd

- hosttest/maker_relink.go: deleted, only the maker relink test used it (with the rig's relink counter).
- hosttest/inventory_contract_stock.go: InvBatchWithStock, InvListProducts, InvWantIDs removed as dead.
- cmd/worker/main_test.go: the maker relink registration check now reads service/events.go.
