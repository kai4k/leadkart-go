-- Command keys of the money and stock commands (PBI-88). A row is inserted in the
-- business transaction, so it exists exactly when the command committed. Unlike
-- common.command_idempotency (the 24 h replay cache) a key never expires.
-- Not tenant-RLS: caller_id already carries the tenant.

-- +goose Up
CREATE TABLE common.command_keys (
    caller_id  text        NOT NULL CHECK (length(caller_id) BETWEEN 1 AND 200),
    command_id uuid        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (caller_id, command_id)
);

-- +goose Down
DROP TABLE common.command_keys;
