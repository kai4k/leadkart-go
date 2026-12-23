-- name: NextInvoiceNumber :one
SELECT nextval('orders.invoice_seq');
