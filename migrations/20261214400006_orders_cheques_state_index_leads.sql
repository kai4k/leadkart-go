-- A rep's Home cheques read the company's cheques in play by the state index, the scope's leads in its
-- index condition (lane ST, fix round 1b).
--
-- Why: the Home's cheque reads (HomeChequeTotals, HomeFirstChequeToDeposit, HomeChequeNoticesDue,
-- HomeLatestOpenBounce) take a rep's scope, the customer leads they may see. Among companies of thousands of
-- customers each, where no list of most common (company, customer) pairs can hold the pairs, the custom plan
-- of a rep's totals and first cheque to deposit read idx_orders_cheques_customer: the scope's whole cheque
-- history in every state, which grows for ever, with the state as a filter.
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
-- An extended statistic on (tenant_id, customer_lead_id) (dependencies, mcv, up to 500 pairs) was tried too: it
-- held the plan only while its list held every (company, customer) pair, and at 4,000 customers a company it
-- did not move it. With this key the plans and their conditions are the same without it, so none is created.
--
-- Proven by TestHomeCheques_Statements_UseTheirIndexes: red without this key (with or without that statistic),
-- green with it. Pre-launch: nothing is backfilled; the index is rebuilt in the migration's transaction.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.idx_orders_cheques_tenant_state;
CREATE INDEX idx_orders_cheques_tenant_state
    ON orders.cheques (tenant_id, state, cheque_date DESC, id DESC, customer_lead_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.idx_orders_cheques_tenant_state;
CREATE INDEX idx_orders_cheques_tenant_state
    ON orders.cheques (tenant_id, state, cheque_date DESC, id DESC);
-- +goose StatementEnd
