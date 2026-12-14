-- A rep's Home cheques read the company's cheques in play by the state index, the scope's leads in its
-- index condition; the (company, customer) statistic on the cheques goes (lane ST, fix round 1b).
--
-- Why: the Home's cheque reads (HomeChequeTotals, HomeFirstChequeToDeposit, HomeChequeNoticesDue,
-- HomeLatestOpenBounce) take a rep's scope, the customer leads they may see. Among companies of thousands of
-- customers each, where no list of most common (company, customer) pairs can hold the pairs, the custom plan
-- of a rep's totals and first cheque to deposit read idx_orders_cheques_customer: the scope's whole cheque
-- history in every state, which grows for ever, with the state as a filter. Migration 20261214400003's
-- statistic (dependencies, mcv, 500 pairs) held the gate's seed of 100 customers a company only because its
-- list held every pair; at 4,000 customers a company it did not move the plan.
--
-- The lead now ends the key of idx_orders_cheques_tenant_state, after the order the reads walk: the company,
-- the state and the scope's leads are all in the index condition. A rep's read is the company's cheques in
-- the asked states (the live work: in hand, deposited, bounced are a few in a hundred of the register), each
-- lead checked on the index entry, so only the scope's rows are fetched; it never reads the scope's history,
-- and the walks keep their order (no sort). The whole company's reads are unchanged, and so are the register's
-- history lists of one state (ListChequesPageNewest), which walk the same prefix.
--
-- Two partial indexes over the in-play states were tried and refused (both beside the tail of 5,000
-- companies, under the custom and the generic plan):
--   - (tenant_id, state, customer_lead_id): the generic plans of HomeLatestOpenBounce and the scope plans of
--     HomeLatestOpenBounce and HomeFirstChequeToDeposit read it and sorted the rows instead of walking an
--     index in order;
--   - (tenant_id, state, cheque_date DESC, id DESC, customer_lead_id): a copy of this index's in-play part,
--     so the whole company's totals and notices chose between the two on a tie.
--
-- The statistic is dropped: with this key the gate holds without it (the plans and their conditions are the
-- same with and without it), so it bought nothing, and ANALYZE of orders.cheques no longer samples 150,000
-- rows for its 500-pair list. The approval requests' statistic of migration 20261214400003 stays.
--
-- Proven by TestHomeCheques_Statements_UseTheirIndexes: red with the statistic alone, green with this key.
-- Pre-launch: nothing is backfilled; the index is rebuilt in the migration's transaction.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.idx_orders_cheques_tenant_state;
CREATE INDEX idx_orders_cheques_tenant_state
    ON orders.cheques (tenant_id, state, cheque_date DESC, id DESC, customer_lead_id);

DROP STATISTICS orders.st_cheques_tenant_customer;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE STATISTICS orders.st_cheques_tenant_customer (dependencies, mcv)
    ON tenant_id, customer_lead_id FROM orders.cheques;
ALTER STATISTICS orders.st_cheques_tenant_customer SET STATISTICS 500;

DROP INDEX orders.idx_orders_cheques_tenant_state;
CREATE INDEX idx_orders_cheques_tenant_state
    ON orders.cheques (tenant_id, state, cheque_date DESC, id DESC);
-- +goose StatementEnd
