-- +goose Up
-- +goose StatementBegin

-- The credit terms a quotation asks for. The order carries them from approval: the confirm gate reads
-- them as the requested terms (a request on the confirm itself wins), checks them against the customer's
-- standard terms, and snapshots the result on the order, which the invoice then copies.
ALTER TABLE orders.quotations
    ADD COLUMN credit_terms_days int NULL CHECK (credit_terms_days BETWEEN 0 AND 365);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE orders.quotations DROP COLUMN IF EXISTS credit_terms_days;

-- +goose StatementEnd
