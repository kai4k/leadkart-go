-- The default inbox lists the recipient's notifications that are not dismissed (INB-C1). Read off
-- idx_notifications_recipient_keyset, which holds every row, the keyset walk stepped over every
-- dismissed notification on the recipient's range before it filled a page, so an inbox open (the
-- topbar's hot path) grew with everything the person had ever dismissed (review GOR-I5). This partial
-- index holds only the live rows, in the walk's order; ListLiveNotificationsForRecipientPage carries
-- `state <> 'dismissed'` as a literal so a generic plan can use it too. The full index stays for the
-- history view (include=dismissed, state=dismissed) and the dedup probe. Nothing is purged: a
-- notification is never deleted (owner rule).

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_notifications_recipient_live_keyset
    ON notifications.notifications (tenant_id, recipient_membership_id, created_at DESC, id DESC)
    WHERE state <> 'dismissed';

-- the table comment promised a purge cron that never existed: nothing is purged
COMMENT ON TABLE notifications.notifications IS
    'Notification aggregate. Tenant-scoped, FORCE RLS. Recipient-scoped at query time. unread → read/dismissed lifecycle. Kept, never purged; the default inbox reads the live rows off idx_notifications_recipient_live_keyset.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

COMMENT ON TABLE notifications.notifications IS
    'Notification aggregate. Tenant-scoped, FORCE RLS. Recipient-scoped at query time. unread → read/dismissed lifecycle; purge cron (read 7d, unread 30d).';
DROP INDEX IF EXISTS notifications.idx_notifications_recipient_live_keyset;

-- +goose StatementEnd
