-- Owner-side seeding of the states a saga waits in, for the stall counts: the rows alone, without the flows behind them.

-- name: SeedReceipt :exec
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, order_id,
        earmark, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
VALUES ('{}', '{}', sqlc.arg(id), sqlc.arg(tenant_id), sqlc.arg(number_seq), sqlc.arg(customer_lead_id), 100, 'neft', current_date, 100, sqlc.arg(order_id),
        sqlc.arg(earmark), sqlc.arg(at), sqlc.arg(member_id), sqlc.narg(cancelled_at), sqlc.arg(cancel_reason), sqlc.narg(cancelled_by));

-- name: SeedOrderInvoiced :exec
UPDATE orders.orders SET invoiced_at = sqlc.arg(at) WHERE id = sqlc.arg(id);

-- name: SeedOrderAdvanceReceipt :exec
UPDATE orders.orders SET token_receipt_id = sqlc.arg(receipt_id) WHERE id = sqlc.arg(id);

-- name: SeedOrderCancelled :exec
UPDATE orders.orders SET cancelled_at = sqlc.arg(at), cancel_requested_at = sqlc.arg(at), cancel_prior_state = 'confirmed',
       cancelled_by_membership_id = sqlc.arg(member_id) WHERE id = sqlc.arg(id);

-- name: SeedOrderStockRelease :exec
UPDATE orders.orders SET stock_release_requested_at = sqlc.arg(at), stock_release_request_id = sqlc.arg(member_id),
       stock_release_reopened_at = sqlc.arg(at), stock_release_prior_state = 'confirmed',
       stock_release_reopened_by_membership_id = sqlc.arg(member_id) WHERE id = sqlc.arg(id);

-- name: SeedOrderAwaitingStock :exec
UPDATE orders.orders SET stock_state = 'awaiting', stock_requested_at = sqlc.arg(at),
       stock_requested_by_membership_id = sqlc.arg(member_id) WHERE id = sqlc.arg(id);
