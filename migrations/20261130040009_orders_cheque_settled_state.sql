-- A settled bounce leaves "bounced and open" (review RCV-I8). When the drawer pays after a bounce, the
-- cheque moves from `bounced` to the new terminal state `settled`: the Bounced list, the Home's
-- bounced-open counter and the notice reminders read `state = 'bounced'` and so drop it at once, and the
-- register gains a `settled` view. The DROP CONSTRAINT only WIDENS the closed list (the Orders closed
-- catalogues are ADR 0063; the cheque register extends them additively, as migration 040004 did);
-- nothing a row holds becomes invalid. Nothing is live, so no backfill.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.cheques DROP CONSTRAINT cheques_state_check;
ALTER TABLE orders.cheques
    ADD CONSTRAINT cheques_state_check CHECK (state IN ('in_hand', 'deposited', 'cleared', 'bounced', 'returned', 'settled'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE orders.cheques DROP CONSTRAINT cheques_state_check;
ALTER TABLE orders.cheques
    ADD CONSTRAINT cheques_state_check CHECK (state IN ('in_hand', 'deposited', 'cleared', 'bounced', 'returned'));

-- +goose StatementEnd
