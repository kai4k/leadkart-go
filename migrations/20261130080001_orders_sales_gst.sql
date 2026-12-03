-- Sales GST by head (PUR-I26): the order and its invoice carry the place of supply and the company's
-- state they were taxed between, the company's round-off rule, and their GST by head (CGST + SGST
-- within a state, IGST between states, each worked out per line by common/gsttax) plus the rupee
-- round-off line. A quotation keeps the same basis inside each revision (the jsonb revision document),
-- so no quotation column changes.
--
-- place_of_supply / company_state_code are always GST state codes (two digits): a sale is never taxed
-- with either side unknown (GOR-I1: the customer's recorded state, never a fallback to the company's;
-- GOR-I2: a company without a GSTIN charges no GST). round_off_rule is the company's invoice.round_off
-- the document was made under, stored rather than read back from round_off_paise <> 0 (GOR-M16).
--
-- Pre-launch: no backfill (GOR-M1). The state columns and the rule have no default, so a development
-- database that already holds orders or invoices fails here and is recreated (BFF_API_CHANGES 5k).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.orders
    ADD COLUMN company_state_code varchar(2) NOT NULL CHECK (company_state_code ~ '^[0-9]{2}$'),
    ADD COLUMN place_of_supply    varchar(2) NOT NULL CHECK (place_of_supply ~ '^[0-9]{2}$'),
    ADD COLUMN round_off_rule     boolean    NOT NULL,
    ADD COLUMN cgst_paise         bigint     NOT NULL DEFAULT 0  CHECK (cgst_paise >= 0),
    ADD COLUMN sgst_paise         bigint     NOT NULL DEFAULT 0  CHECK (sgst_paise >= 0),
    ADD COLUMN igst_paise         bigint     NOT NULL DEFAULT 0  CHECK (igst_paise >= 0),
    ADD COLUMN round_off_paise    bigint     NOT NULL DEFAULT 0  CHECK (round_off_paise BETWEEN -50 AND 50);

ALTER TABLE orders.invoices
    ADD COLUMN company_state_code varchar(2) NOT NULL CHECK (company_state_code ~ '^[0-9]{2}$'),
    ADD COLUMN place_of_supply    varchar(2) NOT NULL CHECK (place_of_supply ~ '^[0-9]{2}$'),
    ADD COLUMN round_off_rule     boolean    NOT NULL,
    ADD COLUMN cgst_paise         bigint     NOT NULL DEFAULT 0  CHECK (cgst_paise >= 0),
    ADD COLUMN sgst_paise         bigint     NOT NULL DEFAULT 0  CHECK (sgst_paise >= 0),
    ADD COLUMN igst_paise         bigint     NOT NULL DEFAULT 0  CHECK (igst_paise >= 0),
    ADD COLUMN round_off_paise    bigint     NOT NULL DEFAULT 0  CHECK (round_off_paise BETWEEN -50 AND 50);

ALTER TABLE orders.orders
    ADD CONSTRAINT orders_orders_tax_heads_check   CHECK (cgst_paise + sgst_paise + igst_paise = tax_paise),
    ADD CONSTRAINT orders_orders_tax_heads_place_check
        CHECK (CASE WHEN place_of_supply = company_state_code THEN igst_paise = 0 ELSE cgst_paise = 0 AND sgst_paise = 0 END),
    ADD CONSTRAINT orders_orders_grand_total_check CHECK (grand_total_paise = subtotal_paise + tax_paise + round_off_paise),
    ADD CONSTRAINT orders_orders_round_off_rule_check CHECK (round_off_rule OR round_off_paise = 0);

ALTER TABLE orders.invoices
    ADD CONSTRAINT orders_invoices_tax_heads_check   CHECK (cgst_paise + sgst_paise + igst_paise = tax_paise),
    ADD CONSTRAINT orders_invoices_tax_heads_place_check
        CHECK (CASE WHEN place_of_supply = company_state_code THEN igst_paise = 0 ELSE cgst_paise = 0 AND sgst_paise = 0 END),
    ADD CONSTRAINT orders_invoices_grand_total_check CHECK (grand_total_paise = subtotal_paise + tax_paise + round_off_paise),
    ADD CONSTRAINT orders_invoices_round_off_rule_check CHECK (round_off_rule OR round_off_paise = 0);

COMMENT ON COLUMN orders.orders.place_of_supply IS
    'GST state code of the customer (the state recorded on the lead), frozen from the approved quotation revision; never inferred.';
COMMENT ON COLUMN orders.orders.round_off_rule IS
    'Whether the company rounded the document total to the rupee (invoice.round_off = nearest_rupee) when the revision was made.';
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
    DROP COLUMN IF EXISTS round_off_rule,
    DROP COLUMN IF EXISTS place_of_supply,
    DROP COLUMN IF EXISTS company_state_code;

ALTER TABLE orders.orders
    DROP COLUMN IF EXISTS round_off_paise,
    DROP COLUMN IF EXISTS igst_paise,
    DROP COLUMN IF EXISTS sgst_paise,
    DROP COLUMN IF EXISTS cgst_paise,
    DROP COLUMN IF EXISTS round_off_rule,
    DROP COLUMN IF EXISTS place_of_supply,
    DROP COLUMN IF EXISTS company_state_code;

-- +goose StatementEnd
