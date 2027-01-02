-- +goose Up
-- Why a consignment note was last corrected by hand (carrier, docket or status). Earlier reasons stay in the row history.
ALTER TABLE dispatch.consignment_notes
    ADD COLUMN IF NOT EXISTS correction_reason text NOT NULL DEFAULT ''
        CONSTRAINT consignment_notes_correction_reason_len CHECK (length(correction_reason) <= 1000);

-- +goose Down
ALTER TABLE dispatch.consignment_notes DROP COLUMN IF EXISTS correction_reason;
