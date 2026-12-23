-- +goose Up
CREATE POLICY q ON app.audit_log_entry FOR SELECT USING (true);
-- +goose Down
DROP POLICY q ON app.audit_log_entry;
