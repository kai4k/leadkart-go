-- Sales GST by head (PUR-I26): the order and its invoice carry the place of supply and the company's
-- state they were taxed between, and their GST by head (CGST + SGST within a state, IGST between
-- states, each worked out per line by common/gsttax) plus the rupee round-off line. A quotation keeps
-- the same basis inside each revision (the jsonb revision document), so no quotation column changes.
--
-- place_of_supply / company_state_code are GST state codes (two digits) or '' when unknown: a company
-- without a GSTIN has no state; a supply with an unknown side is taxed within the state.
--
-- Dev databases only; nothing is live (pre-launch: no backfills, and a migration never reads another
-- module's table, TestArch_UnreleasedMigrationsDoNotBackfillFromAnotherModule). The one UPDATE stays
-- inside this module's own rows so a developer's database that already holds orders keeps migrating:
-- an existing row's states are '' (unknown, so a supply within the state) and its stored tax_paise is
-- split onto CGST (half, rounded down) and SGST (the rest) with no round-off, so its totals stay as
-- they are. The application's rule for new documents is the customer lead's state, else the company's
-- (Orders reads both when a quotation revision is made). Then the money shape is a CHECK. The state
-- columns default to '' like the heads default to 0: the repository always writes them, the default
-- only lets a statistics seed that inserts rows by hand leave them out.

-- +goose Up
-- +goose StatementBegin

SELECT set_config('app.is_platform', 'true', true);

ALTER TABLE orders.orders
    ADD COLUMN company_state_code varchar(2) NOT NULL DEFAULT '' CHECK (company_state_code ~ '^([0-9]{2})?$'),
    ADD COLUMN place_of_supply    varchar(2) NOT NULL DEFAULT '' CHECK (place_of_supply ~ '^([0-9]{2})?$'),
    ADD COLUMN cgst_paise         bigint     NOT NULL DEFAULT 0  CHECK (cgst_paise >= 0),
    ADD COLUMN sgst_paise         bigint     NOT NULL DEFAULT 0  CHECK (sgst_paise >= 0),
    ADD COLUMN igst_paise         bigint     NOT NULL DEFAULT 0  CHECK (igst_paise >= 0),
    ADD COLUMN round_off_paise    bigint     NOT NULL DEFAULT 0  CHECK (round_off_paise BETWEEN -50 AND 50);

ALTER TABLE orders.invoices
    ADD COLUMN company_state_code varchar(2) NOT NULL DEFAULT '' CHECK (company_state_code ~ '^([0-9]{2})?$'),
    ADD COLUMN place_of_supply    varchar(2) NOT NULL DEFAULT '' CHECK (place_of_supply ~ '^([0-9]{2})?$'),
    ADD COLUMN cgst_paise         bigint     NOT NULL DEFAULT 0  CHECK (cgst_paise >= 0),
    ADD COLUMN sgst_paise         bigint     NOT NULL DEFAULT 0  CHECK (sgst_paise >= 0),
    ADD COLUMN igst_paise         bigint     NOT NULL DEFAULT 0  CHECK (igst_paise >= 0),
    ADD COLUMN round_off_paise    bigint     NOT NULL DEFAULT 0  CHECK (round_off_paise BETWEEN -50 AND 50);

UPDATE orders.orders   SET cgst_paise = tax_paise / 2, sgst_paise = tax_paise - tax_paise / 2 WHERE tax_paise > 0;
UPDATE orders.invoices SET cgst_paise = tax_paise / 2, sgst_paise = tax_paise - tax_paise / 2 WHERE tax_paise > 0;

ALTER TABLE orders.orders
    ADD CONSTRAINT orders_orders_tax_heads_check   CHECK (cgst_paise + sgst_paise + igst_paise = tax_paise),
    ADD CONSTRAINT orders_orders_grand_total_check CHECK (grand_total_paise = subtotal_paise + tax_paise + round_off_paise);

ALTER TABLE orders.invoices
    ADD CONSTRAINT orders_invoices_tax_heads_check   CHECK (cgst_paise + sgst_paise + igst_paise = tax_paise),
    ADD CONSTRAINT orders_invoices_grand_total_check CHECK (grand_total_paise = subtotal_paise + tax_paise + round_off_paise);

COMMENT ON COLUMN orders.orders.place_of_supply IS
    'GST state code of the customer (the lead''s state, else the company''s), frozen from the approved quotation revision; '''' when neither is known.';
COMMENT ON COLUMN orders.invoices.place_of_supply IS
    'GST state code the invoice was taxed for, copied from its order; IGST when it differs from company_state_code, else CGST + SGST.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE orders.invoices
    DROP COLUMN IF EXISTS round_off_paise,
    DROP COLUMN IF EXISTS igst_paise,
    DROP COLUMN IF EXISTS sgst_paise,
    DROP COLUMN IF EXISTS cgst_paise,
    DROP COLUMN IF EXISTS place_of_supply,
    DROP COLUMN IF EXISTS company_state_code;

ALTER TABLE orders.orders
    DROP COLUMN IF EXISTS round_off_paise,
    DROP COLUMN IF EXISTS igst_paise,
    DROP COLUMN IF EXISTS sgst_paise,
    DROP COLUMN IF EXISTS cgst_paise,
    DROP COLUMN IF EXISTS place_of_supply,
    DROP COLUMN IF EXISTS company_state_code;

-- +goose StatementEnd
