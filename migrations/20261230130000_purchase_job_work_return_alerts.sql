-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- The daily scan also alerts for job-work inputs due back (CGST Act s.143). The kind list is dropped only to
-- be re-added with the new kind; no row is lost (ADR 0071).
ALTER TABLE purchase.alert_emissions
    DROP CONSTRAINT alert_emissions_kind_check,
    ADD CONSTRAINT alert_emissions_kind_check CHECK (kind IN ('order_overdue', 'bill_due', 'job_work_return_due'));

CREATE INDEX idx_purchase_jw_tenant_open_date ON purchase.jobwork_challans (tenant_id, challan_date, id) WHERE state = 'open';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX purchase.idx_purchase_jw_tenant_open_date;
-- NOT VALID: the alerts already raised stay in the ledger (ADR 0071).
ALTER TABLE purchase.alert_emissions
    DROP CONSTRAINT alert_emissions_kind_check,
    ADD CONSTRAINT alert_emissions_kind_check CHECK (kind IN ('order_overdue', 'bill_due')) NOT VALID;
-- +goose StatementEnd
