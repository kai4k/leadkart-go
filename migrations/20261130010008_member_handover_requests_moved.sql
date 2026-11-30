-- Leavers (ADR 0077), review fix wave (LVR-I8): the permission requests that waited on a leaver go to two
-- approvers. Those of the reports that moved now wait on the reports' new manager; those of the reports
-- that could not move (rank) wait on the next active manager up, the team lead. The row keeps how many of
-- the waiting requests went with the moved reports, so the digest tells each approver their own count.
-- Additive; nothing is backfilled (pre-launch).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE identity.member_handovers
    ADD COLUMN requests_waiting_moved integer NOT NULL DEFAULT 0,
    ADD CONSTRAINT ck_member_handovers_requests_waiting_moved
        CHECK (requests_waiting_moved >= 0 AND requests_waiting_moved <= requests_waiting);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE identity.member_handovers
    DROP CONSTRAINT IF EXISTS ck_member_handovers_requests_waiting_moved,
    DROP COLUMN IF EXISTS requests_waiting_moved;

-- +goose StatementEnd
