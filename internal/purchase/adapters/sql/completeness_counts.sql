-- name: CompletenessSupplierCounts :one
-- GET /data-completeness (workbook importer Task 12): the company's active suppliers (goods are never
-- received from an inactive one), how many miss their state or a licence their kind needs, and how many
-- miss each. Every predicate is ListSuppliersPage's ?missing= filter and mirrors
-- supplier.Presence.MissingFields (the state, state_code ''; licencesByKind: drug_licence for a
-- manufacturer or a trading supplier, mfg_licence for a manufacturer;
-- TestCompletenessCounts_Purchase_MatchTheDomain holds them equal). One pass over the supplier master.
SELECT count(*)::bigint AS records,
       count(*) FILTER (WHERE state_code = ''
                           OR (kind IN ('manufacturer', 'supplier') AND drug_licence = '')
                           OR (kind = 'manufacturer' AND mfg_licence = ''))::bigint AS incomplete,
       count(*) FILTER (WHERE state_code = '')::bigint AS state,
       count(*) FILTER (WHERE kind IN ('manufacturer', 'supplier') AND drug_licence = '')::bigint AS drug_licence,
       count(*) FILTER (WHERE kind = 'manufacturer' AND mfg_licence = '')::bigint AS mfg_licence
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    is_active;

-- name: CompletenessOpeningPayableCounts :one
-- GET /data-completeness (lane OA round 1): the company's open opening payables (what it still owes its
-- suppliers from the old books: the opening rows GET /purchase/payables lists) and the bills among them
-- imported without a number (the rows its ?missing=bill_number opens). Every predicate is ListPayablesPage's
-- opening arm and mirrors OpeningPayable.MissingFields (a bill, number '');
-- TestCompletenessCounts_OpeningPayables_MatchTheDomain holds them equal. One pass over the company's open
-- openings (idx_purchase_opening_payables_payables).
SELECT count(*)::bigint AS records,
       count(*) FILTER (WHERE kind = 'bill' AND number = '')::bigint AS incomplete
FROM   purchase.opening_payables
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    outstanding_paise > 0;
