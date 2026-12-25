-- +goose Up
-- +goose StatementBegin
-- Owner, 2026-12-25 (PBI-82): base prices Rs 50 / 75 / 100. A price the Platform team already edited is kept.
DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    UPDATE platform.lead_tiers
       SET base_price_paisa = CASE code WHEN 'standard' THEN 5000 WHEN 'priority' THEN 7500 ELSE 10000 END
     WHERE updated_by IS NULL;
    PERFORM set_config('app.is_platform', '', true);
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    UPDATE platform.lead_tiers
       SET base_price_paisa = CASE code WHEN 'standard' THEN 50000 WHEN 'priority' THEN 100000 ELSE 200000 END
     WHERE updated_by IS NULL;
    PERFORM set_config('app.is_platform', '', true);
END $$;
-- +goose StatementEnd
