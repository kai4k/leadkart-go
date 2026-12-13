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
