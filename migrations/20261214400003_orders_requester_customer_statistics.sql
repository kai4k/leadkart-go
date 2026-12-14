-- Extended statistics on (tenant_id, created_by_membership_id) of the approval requests and on
-- (tenant_id, customer_lead_id) of the cheques (lane ST).
--
-- Why: a SaaS table holds a long tail of small companies, each with its own members and customers, so the column
-- statistics price a set of one company's requesters or customers at |set| / n_distinct of the whole table, times
-- the company's share: a sliver of what the set holds. On that estimate a custom plan read
--   - a team lead's decide box (ListDecidableApprovalRequests, 12 members) through
--     idx_orders_approval_requests_tenant_requester: the team's requests in every state, sorted, instead of the
--     company's pending requests of the kind (idx_orders_approval_requests_tenant_pending);
--   - a rep's Home cheques (HomeChequeNoticesDue, HomeChequeTotals, 40 leads) through idx_orders_cheques_customer:
--     the scope's whole cheque history in every state, instead of the company's cheques in play
--     (idx_orders_cheques_tenant_state), the Home's live work.
--
-- A requester and a customer belong to one company, so the column determines tenant_id: the functional dependency
-- and the most common pairs let the planner price the set as its own rows. A company's customers are many and
-- alike (hundreds of leads each with its cheque history), more than the default 100 most common pairs hold, so
-- the cheques' statistic keeps 1,000. Proven by TestApprovalBoxes_UseTheirIndexesUnderCustomAndGenericPlans and
-- TestHomeCheques_Statements_UseTheirIndexes beside a tail of 5,000 companies.
--
-- Statistics, not data: nothing is backfilled. They are gathered by ANALYZE; in production autovacuum's ANALYZE
-- keeps them, as it keeps the column statistics.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE STATISTICS orders.st_approval_requests_tenant_requester (dependencies, mcv)
    ON tenant_id, created_by_membership_id FROM orders.approval_requests;

CREATE STATISTICS orders.st_cheques_tenant_customer (dependencies, mcv)
    ON tenant_id, customer_lead_id FROM orders.cheques;
ALTER STATISTICS orders.st_cheques_tenant_customer SET STATISTICS 1000;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP STATISTICS orders.st_cheques_tenant_customer;
DROP STATISTICS orders.st_approval_requests_tenant_requester;
-- +goose StatementEnd
