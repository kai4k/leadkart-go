-- Command keys of the money and stock commands (PBI-88). A row is inserted in the
-- business transaction, so it exists exactly when the command committed. Unlike
-- common.command_idempotency (the 24 h replay cache) a key never expires.
-- Not tenant-RLS: scope is "tenant:<tenant_id>:<acted-on tenant>",
-- so it carries the tenant id in its prefix. Keys are kept forever (ADR 0031).

-- +goose Up
CREATE TABLE common.command_keys (
    scope      text        NOT NULL CHECK (length(scope) BETWEEN 1 AND 200),
    command_id uuid        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (scope, command_id)
);

-- +goose Down
DROP TABLE common.command_keys;
