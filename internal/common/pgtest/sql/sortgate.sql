-- The row count of a statement under test (sortgate.go). lk_statement is replaced by the statement, parenthesised, at the driver.

-- name: CountStatementRows :one
SELECT count(*) FROM lk_statement counted;

-- name: CountStatementMatchedRows :one
SELECT count(*) FROM lk_statement counted WHERE matched;
