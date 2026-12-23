-- +goose Up
CREATE POLICY p ON app.audit_log_entry FOR UPDATE USING (true);
-- +goose Down
DROP POLICY p ON app.audit_log_entry;
