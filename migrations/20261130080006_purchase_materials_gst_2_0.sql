-- GST 2.0 (in force since 22 Sept 2025): the slabs are 0, 5, 18 and 40%. A purchase material's rate is
-- one of them (the material domain refuses any other), so the column's integrity bound moves from 28%
-- to the highest slab, 40%. The CHECK is replaced, not loosened past the tax rule's bound: ADR 0070
-- (business rules live in the domain and the company policy; integrity bounds stay in the schema).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE purchase.materials DROP CONSTRAINT materials_gst_rate_bps_check;
ALTER TABLE purchase.materials ADD CONSTRAINT materials_gst_rate_bps_check CHECK (gst_rate_bps BETWEEN 0 AND 4000);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE purchase.materials DROP CONSTRAINT materials_gst_rate_bps_check;
ALTER TABLE purchase.materials ADD CONSTRAINT materials_gst_rate_bps_check CHECK (gst_rate_bps BETWEEN 0 AND 2800) NOT VALID;

-- +goose StatementEnd
