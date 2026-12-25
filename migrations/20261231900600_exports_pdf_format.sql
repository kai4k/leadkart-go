-- LeadKart Go — a report is also asked as PDF (report contract v1, ADR 0094:
-- the format check is widened, so it is dropped and added again).

-- +goose Up
-- +goose StatementBegin
ALTER TABLE exports.requests DROP CONSTRAINT exports_requests_format_check;
ALTER TABLE exports.requests ADD CONSTRAINT exports_requests_format_check CHECK (format IN ('csv','xlsx','json','pdf'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DELETE FROM exports.requests WHERE format = 'pdf';
ALTER TABLE exports.requests DROP CONSTRAINT exports_requests_format_check;
ALTER TABLE exports.requests ADD CONSTRAINT exports_requests_format_check CHECK (format IN ('csv','xlsx','json'));
-- +goose StatementEnd
