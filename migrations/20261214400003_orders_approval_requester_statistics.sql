-- Extended statistics on (tenant_id, created_by_membership_id) of the approval requests (lane ST).
--
-- Why: a SaaS table holds a long tail of small companies, each with its own members, so the column statistics
-- price a set of one company's requesters at |set| / n_distinct of the whole table, times the company's share: a
-- sliver of what the set holds. On that estimate the custom plan of a team lead's decide box
-- (ListDecidableApprovalRequests, 12 members) read idx_orders_approval_requests_tenant_requester: the team's
-- requests in every state, sorted, instead of the company's pending requests of the kind
-- (idx_orders_approval_requests_tenant_pending).
--
-- A requester belongs to one company, so the column determines tenant_id: the functional dependency and the most
-- common pairs let the planner price the set as its own rows. The default statistics target is kept. Proven by
-- TestApprovalBoxes_UseTheirIndexesUnderCustomAndGenericPlans beside a tail of 5,000 companies.
--
-- (A rep's Home cheques are bounded by an index key instead, migration 20261214400006.)
--
-- Statistics, not data: nothing is backfilled. They are gathered by ANALYZE; in production autovacuum's ANALYZE
-- keeps them, as it keeps the column statistics.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE STATISTICS orders.st_approval_requests_tenant_requester (dependencies, mcv)
    ON tenant_id, created_by_membership_id FROM orders.approval_requests;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP STATISTICS orders.st_approval_requests_tenant_requester;
-- +goose StatementEnd
