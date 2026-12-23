-- +goose Up
-- Bound the three *_code columns that were bare text. Each bound is the longest value the domain or an
-- existing CHECK admits: the HSN CHECK allows 4-10 characters, the call outcomes top out at
-- 'wrong_number' (12), and a postal state code is at most 4 characters (common/postaladdress).
ALTER TABLE inventory.products ALTER COLUMN hsn_code TYPE varchar(10);
ALTER TABLE platform.verification_calls ALTER COLUMN outcome_code TYPE varchar(16);
ALTER TABLE identity.tenants ALTER COLUMN admin_address_state_code TYPE varchar(4);

-- +goose Down
ALTER TABLE identity.tenants ALTER COLUMN admin_address_state_code TYPE text;
ALTER TABLE platform.verification_calls ALTER COLUMN outcome_code TYPE text;
ALTER TABLE inventory.products ALTER COLUMN hsn_code TYPE text;
