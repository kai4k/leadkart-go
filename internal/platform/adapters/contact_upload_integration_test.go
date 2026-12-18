//go:build integration

// arch-test:no-synctest — the proofs run against a real Postgres; there is no clock-only seam to fake.
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-parallel — the fixtures truncate the shared database.
// arch-test:raw-sql-justified — the explain gate seeds thousands of upload rows as the schema owner in one statement, copied from
//   one real row, for realistic statistics; the repository writes one row at a time.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// An upload round trips its chunks and its one approval, and the reader counts its contacts by state and pages what is still open.
func TestContactUpload_RoundTripAndReader(t *testing.T) {
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	uploads := adapters.NewContactUploadRepository(pool, tx)
	contacts := adapters.NewUnverifiedContactRepository(pool, tx)
	reader := adapters.NewContactUploadReader(pool, tx)
	staff := unverifiedcontact.MembershipID(ids.NewV7().String())
	uploadID := contactupload.ID(ids.NewV7().String())

	up, err := contactupload.New(uploadID, "pcd.xlsx", staff, nowUTC())
	require.NoError(t, err)
	require.NoError(t, uploads.Add(t.Context(), up))
	var contactIDs []unverifiedcontact.ID
	for i, mobile := range []string{uniqueMobile(), uniqueMobile(), uniqueMobile()} {
		id := unverifiedcontact.ID(ids.NewV7().String())
		c, err := unverifiedcontact.NewInUpload(id, contactForm(t, "Pharma "+string(rune('A'+i)), mobile), staff, uploadID.String(), nowUTC())
		require.NoError(t, err)
		require.NoError(t, contacts.Add(t.Context(), c))
		contactIDs = append(contactIDs, id)
	}
	require.NoError(t, uploads.UpdateByID(t.Context(), uploadID, func(u *contactupload.Upload) (bool, error) { return true, u.AddChunk(3, 3) }))

	got, err := reader.GetUpload(t.Context(), uploadID)
	require.NoError(t, err)
	require.Equal(t, 3, got.Upload.Rows)
	require.Equal(t, 3, got.StateCounts["new"])
	require.Equal(t, 3, got.Pending)
	require.Nil(t, got.Upload.Approval)

	open, err := reader.OpenContactIDs(t.Context(), uploadID, nowUTC().Add(time.Hour), "", 2)
	require.NoError(t, err)
	require.Len(t, open, 2)
	rest, err := reader.OpenContactIDs(t.Context(), uploadID, nowUTC().Add(time.Hour), open[1], 2)
	require.NoError(t, err)
	require.Len(t, rest, 1)
	earlier, err := reader.OpenContactIDs(t.Context(), uploadID, nowUTC().Add(-time.Hour), "", 10)
	require.NoError(t, err)
	require.Empty(t, earlier, "contacts created after the approval are not the approval's")

	approval := contactupload.Approval{Tier: platformlead.TierStandard, Reason: "checked the sheet"}
	require.NoError(t, uploads.UpdateByID(t.Context(), uploadID, func(u *contactupload.Upload) (bool, error) {
		return true, u.Approve(approval, staff, nowUTC())
	}))
	err = uploads.UpdateByID(t.Context(), uploadID, func(u *contactupload.Upload) (bool, error) {
		return true, u.Approve(approval, staff, nowUTC())
	})
	require.ErrorIs(t, err, contactupload.ErrAlreadyApproved)
	reread, err := uploads.GetByID(t.Context(), uploadID)
	require.NoError(t, err)
	require.NotNil(t, reread.Approval())

	listed, err := reader.ListUploads(t.Context(), listquery.Sort{Key: query.SortUploadedAt, Dir: listquery.Desc}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, uploadID, listed[0].Upload.ID)
	require.False(t, listed[0].Counted, "the list never counts the contacts")
	require.Empty(t, listed[0].StateCounts)
	require.Equal(t, 1, listed[0].Pending, "an approved upload with contacts left to verify is approving")
	after, err := reader.GetUpload(t.Context(), uploadID)
	require.NoError(t, err)
	require.True(t, after.Counted)
	require.Zero(t, after.ApprovedCount, "nothing the approval verified yet")
	_, err = reader.GetUpload(t.Context(), contactupload.ID(ids.NewV7().String()))
	require.ErrorIs(t, err, contactupload.ErrNotFound)
	_ = contactIDs
}

// Both walks of the uploads list read idx_cu_uploaded in order beside a realistic table: no Seq Scan, no Sort.
func TestContactUploadStatements_WalkTheirIndex(t *testing.T) {
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	staff := unverifiedcontact.MembershipID(ids.NewV7().String())
	seed, err := contactupload.New(contactupload.ID(ids.NewV7().String()), "seed.xlsx", staff, nowUTC())
	require.NoError(t, err)
	require.NoError(t, adapters.NewContactUploadRepository(pool, tx).Add(t.Context(), seed))
	sharedPG.GiveBack(t, pgtest.Rows{Table: "platform.contact_uploads", Where: "true"})
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	defer func() { _ = owner.Close(t.Context()) }()
	_, err = owner.Exec(t.Context(), `INSERT INTO platform.contact_uploads
		SELECT (jsonb_populate_record(NULL::platform.contact_uploads, to_jsonb(t) || jsonb_build_object(
		  'id', md5('u-' || g)::uuid, 'uploaded_at', timestamptz '2026-12-01' - (g || ' minutes')::interval))).*
		FROM platform.contact_uploads t, generate_series(1, 3000) g
		WHERE t.id = (SELECT id FROM platform.contact_uploads LIMIT 1)`)
	require.NoError(t, err)
	sharedPG.Analyze(t, "platform.contact_uploads")

	conn, err := pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionPlatform(t, t.Context(), conn.Conn())

	var rows []pgtest.SortGateRow
	for stmt, cursor := range map[string]map[string]any{
		"ListContactUploadsNewest": {"cursor_time": pagination.FirstPageTime(true), "cursor_id": uuid.Max.String()},
		"ListContactUploadsOldest": {"cursor_time": pagination.FirstPageTime(false), "cursor_id": pagination.FirstPageIDAsc},
	} {
		named := map[string]any{"page_size": int32(51)}
		for k, v := range cursor {
			named[k] = v
		}
		rows = append(rows, pgtest.SortGateRow{
			Name: stmt, Statement: pgtest.ShippedStatement(t, "sql/contact_uploads.sql", stmt), Named: named,
			Tenant: uuid.NewString(), Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}, WantIndexes: []string{"idx_cu_uploaded"},
		})
	}
	pgtest.SortGate(t, conn.Conn(), rows)
}

// Two first chunks of one import race: the second insert is the retryable ErrExists, not an anonymous failure.
func TestContactUpload_ASecondFirstChunkIsErrExists(t *testing.T) {
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	uploads := adapters.NewContactUploadRepository(pool, pg.NewTransactor(pool))
	staff := unverifiedcontact.MembershipID(ids.NewV7().String())
	id := contactupload.ID(ids.NewV7().String())
	for i := range 2 {
		up, err := contactupload.New(id, "twice.xlsx", staff, nowUTC())
		require.NoError(t, err)
		err = uploads.Add(t.Context(), up)
		if i == 0 {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, contactupload.ErrExists)
		}
	}
}

// approved_count counts what the approval verified: a contact staff verified by a call before the approval is verified, but not the
// approval's (review M11).
func TestContactUpload_ApprovedCountLeavesOutWhatACallVerifiedBeforeTheApproval(t *testing.T) {
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	uploads := adapters.NewContactUploadRepository(pool, tx)
	contacts := adapters.NewUnverifiedContactRepository(pool, tx)
	reader := adapters.NewContactUploadReader(pool, tx)
	staff := unverifiedcontact.MembershipID(ids.NewV7().String())
	uploadID := contactupload.ID(ids.NewV7().String())
	up, err := contactupload.New(uploadID, "pcd.xlsx", staff, nowUTC().Add(-2*time.Hour))
	require.NoError(t, err)
	require.NoError(t, uploads.Add(t.Context(), up))
	var contactIDs []unverifiedcontact.ID
	for i := range 2 {
		id := unverifiedcontact.ID(ids.NewV7().String())
		c, err := unverifiedcontact.NewInUpload(id, contactForm(t, "Pharma "+string(rune('A'+i)), uniqueMobile()), staff, uploadID.String(), nowUTC().Add(-2*time.Hour))
		require.NoError(t, err)
		require.NoError(t, contacts.Add(t.Context(), c))
		contactIDs = append(contactIDs, id)
	}
	require.NoError(t, uploads.UpdateByID(t.Context(), uploadID, func(u *contactupload.Upload) (bool, error) { return true, u.AddChunk(2, 2) }))

	// staff verify the first by a call, an hour before the approval
	tiers, outbox := adapters.NewLeadTierReader(pool), adapters.NewOutboxEnqueuer()
	byCall := command.NewVerifyUnverifiedContactHandler(tx, contacts, tiers, outbox, func() time.Time { return nowUTC().Add(-time.Hour) },
		func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	_, err = byCall.Handle(t.Context(), command.VerifyUnverifiedContactCommand{ContactID: contactIDs[0], VerifiedBy: staff, Tier: platformlead.TierStandard, ConsentGiven: true})
	require.NoError(t, err)

	require.NoError(t, uploads.UpdateByID(t.Context(), uploadID, func(u *contactupload.Upload) (bool, error) {
		return true, u.Approve(contactupload.Approval{Tier: platformlead.TierStandard, Reason: "checked the sheet"}, staff, nowUTC())
	}))
	// the approval's worker step verifies the other one, a minute later
	batch := command.NewVerifyUploadContactHandler(tx, contacts, tiers, outbox, func() time.Time { return nowUTC().Add(time.Minute) },
		func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	ok, err := batch.Handle(t.Context(), command.VerifyUploadContactCommand{ContactID: contactIDs[1], UploadID: uploadID, Tier: platformlead.TierStandard, ApprovedBy: staff})
	require.NoError(t, err)
	require.True(t, ok)

	got, err := reader.GetUpload(t.Context(), uploadID)
	require.NoError(t, err)
	require.Equal(t, 2, got.StateCounts["verified"], "both are verified")
	require.Equal(t, 1, got.ApprovedCount, "only the one the approval verified is its count")
}
