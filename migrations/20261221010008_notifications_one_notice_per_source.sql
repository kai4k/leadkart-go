-- One notice per recipient and source id (plan W3 lists 3, fix wave 1, I8): a unique index holds it, not a time window.
--
-- A redelivery that came after the 5-minute window (the worker died before the router recorded the message) wrote a
-- second notice. The key is the one the window used: company, recipient, category, source module, type and id. The
-- sources that legitimately repeat the same id after a while stay on the window and out of the index:
--   lead / lead_assigned   a lead assigned to the same member a second time
--   work_item              a work item assigned again, or overdue again
--   cheque_bounced         a cheque that bounces again (notification.RepeatsAfterTheWindow lists them in code)
-- A new source type is once-only until it is listed there on purpose.
--
-- Fix wave 2 (F4): the discriminator lives in the source id, so a second notice of one source is a different key and
-- the index never refuses it: an order's id is `orderId:confirmedAtUnix` (a reconfirm after a send-back is a second
-- notice), an expiry tier's is `batchId:tierDays:lastSellableDay` (a policy change moves the day). Only the three
-- sources above repeat the same id, and notification.RepeatsAfterTheWindow and this predicate must change together:
-- TestNotificationRepository_TheIndexPredicateAgreesWithRepeatsAfterTheWindow checks every source type and category.
-- The precheck below refuses a development database that holds two notices of one old key, a reconfirmed order's
-- or a re-emitted tier's among them (they were made by the old ids): reset it.
--
-- Pre-launch: no backfill. A development database that already holds two notices of one key is refused with the count
-- and reset with the documented `task` reset command; no row is deleted or rewritten here.

-- +goose Up
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
DO $$
DECLARE n bigint;
BEGIN
    SELECT count(*) INTO n FROM (
        SELECT 1 FROM notifications.notifications
        WHERE  source_entity_id <> ''
          AND  source_entity_type NOT IN ('work_item', 'cheque_bounced')
          AND  NOT (source_entity_type = 'lead' AND category = 'lead_assigned')
        GROUP  BY tenant_id, recipient_membership_id, category, source_module, source_entity_type, source_entity_id
        HAVING count(*) > 1) d;
    IF n > 0 THEN
        RAISE EXCEPTION 'notifications: % recipient/source keys hold more than one notice; this database predates one-notice-per-source: reset it (no rows are rewritten here)', n;
    END IF;
END $$;
-- +goose StatementEnd

CREATE UNIQUE INDEX uq_notifications_once_per_source
    ON notifications.notifications (tenant_id, recipient_membership_id, category, source_module, source_entity_type, source_entity_id)
    WHERE source_entity_id <> ''
      AND source_entity_type NOT IN ('work_item', 'cheque_bounced')
      AND NOT (source_entity_type = 'lead' AND category = 'lead_assigned');

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX notifications.uq_notifications_once_per_source;
