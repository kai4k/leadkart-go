//go:build integration

// arch-test:no-synctest — the proofs run against a real Postgres; there is no clock-only seam to fake.
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-parallel — the fixtures truncate the shared database.
// arch-test:raw-sql-justified — the explain gate seeds thousands of upload rows as the schema owner in one statement, copied from
//   one real row, for realistic statistics; the repository writes one row at a time.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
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
	now := nowUTC()
	s := newUploadScene(t, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	byCall := command.NewVerifyUnverifiedContactHandler(s.tx, s.contacts, adapters.NewVerificationCallRepository(s.pool, s.tx), adapters.NewLeadTierReader(s.pool), adapters.NewOutboxEnqueuer(),
		func() time.Time { return now.Add(-time.Hour) }, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	_, err := byCall.Handle(t.Context(), command.VerifyUnverifiedContactCommand{ContactID: s.ids[0], VerifiedBy: s.staff, Tier: platformlead.TierStandard, ConsentGiven: true})
	require.NoError(t, err)
	ev := s.approve(t, now)
	require.NoError(t, s.runApproval(t, ev))
	s.publish(t, s.ids[0], platformlead.ViaCall)
	s.publish(t, s.ids[1], platformlead.ViaBatch)

	got, err := s.reader.GetUpload(t.Context(), s.upload)
	require.NoError(t, err)
	require.Equal(t, 2, got.StateCounts["verified"], "both are verified")
	require.Equal(t, 1, got.ApprovedCount, "only the one the approval verified is its count")
}

// uploadScene is an upload of contacts created at the given times, not yet approved.
type uploadScene struct {
	pool     *pgxpool.Pool
	tx       *pg.Transactor
	uploads  *adapters.ContactUploadRepository
	contacts *adapters.UnverifiedContactRepository
	reader   *adapters.ContactUploadReader
	staff    unverifiedcontact.MembershipID
	upload   contactupload.ID
	ids      []unverifiedcontact.ID
}

func newUploadScene(t *testing.T, createdAt ...time.Time) uploadScene {
	t.Helper()
	sharedPG.TruncateAll(t)
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	s := uploadScene{
		pool: pool, tx: tx, uploads: adapters.NewContactUploadRepository(pool, tx), contacts: adapters.NewUnverifiedContactRepository(pool, tx),
		reader: adapters.NewContactUploadReader(pool, tx), staff: unverifiedcontact.MembershipID(ids.NewV7().String()), upload: contactupload.ID(ids.NewV7().String()),
	}
	up, err := contactupload.New(s.upload, "pcd.xlsx", s.staff, createdAt[0])
	require.NoError(t, err)
	require.NoError(t, s.uploads.Add(t.Context(), up))
	for i, at := range createdAt {
		id := unverifiedcontact.ID(ids.NewV7().String())
		c, err := unverifiedcontact.NewInUpload(id, contactForm(t, "Pharma "+string(rune('A'+i)), uniqueMobile()), s.staff, s.upload.String(), at)
		require.NoError(t, err)
		require.NoError(t, s.contacts.Add(t.Context(), c))
		s.ids = append(s.ids, id)
	}
	require.NoError(t, s.uploads.UpdateByID(t.Context(), s.upload, func(u *contactupload.Upload) (bool, error) { return true, u.AddChunk(len(createdAt), len(createdAt)) }))
	return s
}

func (s uploadScene) approve(t *testing.T, at time.Time) integrationevents.ContactUploadApprovedV1 {
	t.Helper()
	require.NoError(t, s.uploads.UpdateByID(t.Context(), s.upload, func(u *contactupload.Upload) (bool, error) {
		return true, u.Approve(contactupload.Approval{Tier: platformlead.TierStandard, Reason: "checked the sheet"}, s.staff, at)
	}))
	return integrationevents.ContactUploadApprovedV1{UploadID: s.upload.String(), Tier: "standard", Reason: "checked the sheet", ByMembershipID: s.staff.String(), OccurredAtUTC: at}
}

// runApproval is the worker step: the run of the approval's event, its contacts verified a minute after the approval.
func (s uploadScene) runApproval(t *testing.T, ev integrationevents.ContactUploadApprovedV1) error {
	t.Helper()
	one := command.NewVerifyUploadContactHandler(s.tx, s.contacts, adapters.NewVerificationCallRepository(s.pool, s.tx), adapters.NewLeadTierReader(s.pool), adapters.NewOutboxEnqueuer(),
		func() time.Time { return ev.OccurredAtUTC.Add(time.Minute) }, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	return command.NewVerifyUploadContactsHandler(s.reader, one, 10).Handle(t.Context(), ev)
}

func (s uploadScene) logCall(t *testing.T, contact unverifiedcontact.ID, consent bool, at time.Time) {
	t.Helper()
	call, err := verificationcall.New(verificationcall.ID(ids.NewV7().String()), contact, verificationcall.OutcomeVerified, "", time.Time{}, time.Time{}, s.staff, at)
	require.NoError(t, err)
	require.NoError(t, call.RecordConsent(consent))
	require.NoError(t, adapters.NewVerificationCallRepository(s.pool, s.tx).Add(t.Context(), call))
}

func (s uploadScene) pending(t *testing.T) (listed, detail int) {
	t.Helper()
	rows, err := s.reader.ListUploads(t.Context(), listquery.Sort{Key: query.SortUploadedAt, Dir: listquery.Desc}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	got, err := s.reader.GetUpload(t.Context(), s.upload)
	require.NoError(t, err)
	return rows[0].Pending, got.Pending
}

// A contact who said No on a call is not published by the approval and does not keep the upload approving (re-review N1): the others
// are verified, that one stays in the queue, and the upload reaches its end state.
func TestContactUpload_ADeclinedContactIsNotPublishedAndTheUploadStillFinishes(t *testing.T) {
	now := nowUTC()
	s := newUploadScene(t, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	s.logCall(t, s.ids[1], false, now.Add(-time.Hour))
	ev := s.approve(t, now)
	require.NoError(t, s.runApproval(t, ev))

	require.Equal(t, unverifiedcontact.StateVerified, s.stateOf(t, s.ids[0]))
	require.NotEqual(t, unverifiedcontact.StateVerified, s.stateOf(t, s.ids[1]), "the contact that said No is not published")
	listed, detail := s.pending(t)
	require.Zero(t, listed, "nothing is left for the approval to verify: the upload is approved")
	require.Zero(t, detail)
}

// A contact that lands after the approval's time is not the approval's (the run's bound), so it must not keep the upload approving
// either (re-review N3): the probe and the counts use the same bound.
func TestContactUpload_AContactCreatedAfterTheApprovalDoesNotKeepItApproving(t *testing.T) {
	now := nowUTC()
	s := newUploadScene(t, now.Add(-2*time.Hour), now.Add(time.Minute))
	ev := s.approve(t, now)
	require.NoError(t, s.runApproval(t, ev))

	require.Equal(t, unverifiedcontact.StateNew, s.stateOf(t, s.ids[1]), "the approval did not take it")
	listed, detail := s.pending(t)
	require.Zero(t, listed)
	require.Zero(t, detail)
}

// approved_count is what the approval verified: a contact staff verified by a call after the approval is not its (re-review M11).
func TestContactUpload_ApprovedCountLeavesOutWhatACallVerifiedAfterTheApproval(t *testing.T) {
	now := nowUTC()
	s := newUploadScene(t, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	ev := s.approve(t, now)
	byCall := command.NewVerifyUnverifiedContactHandler(s.tx, s.contacts, adapters.NewVerificationCallRepository(s.pool, s.tx), adapters.NewLeadTierReader(s.pool), adapters.NewOutboxEnqueuer(),
		func() time.Time { return now.Add(time.Minute) }, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	_, err := byCall.Handle(t.Context(), command.VerifyUnverifiedContactCommand{ContactID: s.ids[1], VerifiedBy: s.staff, Tier: platformlead.TierStandard, ConsentGiven: true})
	require.NoError(t, err)
	require.NoError(t, s.runApproval(t, ev))
	s.publish(t, s.ids[0], platformlead.ViaBatch)
	s.publish(t, s.ids[1], platformlead.ViaCall)

	got, err := s.reader.GetUpload(t.Context(), s.upload)
	require.NoError(t, err)
	require.Equal(t, 2, got.StateCounts["verified"])
	require.Equal(t, 1, got.ApprovedCount, "only the one the approval verified")
}

func (s uploadScene) stateOf(t *testing.T, id unverifiedcontact.ID) unverifiedcontact.State {
	t.Helper()
	var st unverifiedcontact.State
	require.NoError(t, s.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		c, err := s.contacts.GetByID(ctx, id)
		if err == nil {
			st = c.State()
		}
		return err
	}))
	return st
}

// publish is the worker step that writes a verified contact's lead, driven by its verified event.
func (s uploadScene) publish(t *testing.T, id unverifiedcontact.ID, via platformlead.VerifiedVia) {
	t.Helper()
	var leadID string
	require.NoError(t, s.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		c, err := s.contacts.GetByID(ctx, id)
		if err == nil {
			leadID = c.PlatformLeadID()
		}
		return err
	}))
	leads := adapters.NewPlatformLeadRepository(s.pool, s.tx)
	publish := command.NewPublishLeadHandler(s.tx, s.contacts, adapters.NewMobileRegistry(s.pool), leads, adapters.NewOutboxEnqueuer(), nowUTC)
	ev := integrationevents.ContactVerifiedV1{ContactID: id.String(), PlatformLeadID: leadID, Tier: "standard", SaleLimit: 3, BasePricePaisa: 50000,
		VerifiedVia: string(via), VerifiedByMembershipID: s.staff.String(), OccurredAtUTC: nowUTC()}
	require.NoError(t, publish.Handle(t.Context(), command.PublishLeadCommand{Event: ev}))
}

// Two calls logged at the same instant: the one with the higher id is the latest answer, for the SQL that counts and probes and for
// the Go that decides (L2 of the leftovers re-review): the contact whose latest answer is Yes is verified by the approval, not skipped
// as declined because the older No came first out of the list.
func TestContactUpload_TwoCallsAtOneInstantAgreeOnTheLatestConsent(t *testing.T) {
	now := nowUTC()
	s := newUploadScene(t, now.Add(-2*time.Hour))
	at := now.Add(-time.Hour)
	s.logCall(t, s.ids[0], false, at) // the lower id: the older answer
	s.logCall(t, s.ids[0], true, at)  // the higher id: the latest answer
	var calls []*verificationcall.VerificationCall
	require.NoError(t, s.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		var err error
		calls, err = adapters.NewVerificationCallRepository(s.pool, s.tx).ListByContact(ctx, s.ids[0])
		return err
	}))
	require.Len(t, calls, 2)
	require.True(t, *calls[0].ConsentGiven(), "newest first: the tie is broken by the id, descending")

	require.NoError(t, s.runApproval(t, s.approve(t, now)))
	require.Equal(t, unverifiedcontact.StateVerified, s.stateOf(t, s.ids[0]), "the latest answer is Yes: the approval verifies it")
}
