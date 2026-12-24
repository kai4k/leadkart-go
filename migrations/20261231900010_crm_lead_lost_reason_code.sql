-- +goose Up
-- Why a lead was lost, from a closed set beside the person's words. '' for a lead that is not lost.
ALTER TABLE crm.crm_leads
    ADD COLUMN lost_reason_code varchar(30) NOT NULL DEFAULT ''
    CHECK (lost_reason_code IN ('','price','competitor','no_requirement','not_reachable','wrong_contact','credit_terms','product_not_available','duplicate','other'));

-- +goose Down
ALTER TABLE crm.crm_leads DROP COLUMN lost_reason_code;
