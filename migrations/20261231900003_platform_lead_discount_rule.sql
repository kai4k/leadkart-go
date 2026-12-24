-- LeadKart Go — the volume discount staff set for marketplace prices (ADR 0065): one row, seeded with the rule that was
-- hard-coded. Readable by all, writable by the platform only, like platform.lead_tiers.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE platform.lead_discount_rule (
    only_row      boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    per_share_bps int NOT NULL CHECK (per_share_bps BETWEEN 0 AND 5000),
    cap_bps       int NOT NULL CHECK (cap_bps BETWEEN 0 AND 5000),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    updated_by    uuid
);

INSERT INTO platform.lead_discount_rule (per_share_bps, cap_bps) VALUES (500, 3000);

ALTER TABLE platform.lead_discount_rule ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.lead_discount_rule FORCE ROW LEVEL SECURITY;

CREATE POLICY ldr_select ON platform.lead_discount_rule
    FOR SELECT
    USING (true);

CREATE POLICY ldr_write ON platform.lead_discount_rule
    FOR ALL
    USING (app.is_platform())
    WITH CHECK (app.is_platform());
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE platform.lead_discount_rule;
-- +goose StatementEnd
