package adapters

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// UnverifiedContactReader is the pgx/sqlc read-model for the supply console's contacts ([query.ContactLister] and
// [query.ContactReader]). unverified_contacts is platform-only (RLS uvc_platform_only USING app.is_platform()), so every read
// MUST run in a TxScopePlatform tx that binds the platform GUC: a bare pool checkout has is_platform()=false and FORCE RLS
// filters every row out. The GUC is tx-local, so middleware cannot set it for a later separate checkout. The list's filters
// are optional arms, so it reads with custom plans.
type UnverifiedContactReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewUnverifiedContactReader wires the reader.
func NewUnverifiedContactReader(pool *pgxpool.Pool, tx *pg.Transactor) *UnverifiedContactReader {
	return &UnverifiedContactReader{tx: tx, q: db.New(pool)}
}

var (
	_ query.ContactLister = (*UnverifiedContactReader)(nil)
	_ query.ContactReader = (*UnverifiedContactReader)(nil)
)

// contactScanBudget is the LIST SCAN BUDGET of the contact list: the most index rows one list read walks, whatever the filters keep.
// A read of the list is a walk of its ordered index with the filters as residuals, so a filter that keeps few rows would otherwise read
// the table to find a page. 1,000 is the read that is always cheap and rarely short: about a thousand index tuples (some forty kilobytes,
// a handful of index pages) and at most as many heap fetches, a few milliseconds warm and a few tens cold, so no request holds a
// connection for long; and at a match rate of one row in twenty a page of fifty still fills in one read. A read that spends the budget
// before the page fills answers the rows it found, even none, with more=true and a cursor on the last key it scanned (DynamoDB's
// FilterExpression and LastEvaluatedKey, the same trade: bounded work per request for a page that may be short).
const contactScanBudget = 1000

// contactMobileCap is the most holders of one mobile number the lookup reads: the live contact and the closed twins before it, a handful.
const contactMobileCap = 50

// ListContacts answers the contacts in the sort after the cursor, limit at most, and where its read stopped at the scan budget the key
// to resume after. A number search is a lookup of that number's holders. Otherwise each state filtered (none: one read, every state)
// is one budgeted walk, and the walks merge: the page is complete only up to the earliest key a walk that did not reach the end of the
// index stopped at, so the rows beyond it are dropped and read again by the next page.
func (r *UnverifiedContactReader) ListContacts(
	ctx context.Context, sort listquery.Sort, f query.ContactFilter, cursor pagination.Cursor, limit int,
) (query.ContactScan, error) {
	desc := sort.Desc()
	t, _, id := bound(cursor, desc)
	states := f.States
	if len(states) == 0 {
		states = []string{""} // no state filter: one statement, every state
	}
	var out []query.UnverifiedContactView
	var horizon *query.ContactResume // the earliest key (in the sort's order) a walk that did not reach the index's end stopped at
	err := r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := pg.SetCustomPlansOnTx(ctx, tx); err != nil {
			return err
		}
		q := r.q.WithTx(tx)
		params := db.ListContactsNewestParams{
			CallbackDue: f.CallbackDue, NowAt: pgconv.PgRequiredTimestamp(f.NowAt),
			StateGeo: pgconv.ZeroToNil(f.StateGeo), City: pgconv.ZeroToNil(f.City), FromAt: pgconv.PgTimestampPtr(f.From), ToAt: pgconv.PgTimestampPtr(f.To),
			QName:      pgconv.ZeroToNil(f.QName),
			CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), ScanBudget: contactScanBudget, PageSize: pageLimit(limit),
		}
		if f.QMobile != "" {
			rows, err := q.ListContactsByMobile(ctx, db.ListContactsByMobileParams{
				Mobile: f.QMobile, MobileScanCap: contactMobileCap, CallbackDue: params.CallbackDue, NowAt: params.NowAt, StateGeo: params.StateGeo,
				City: params.City, FromAt: params.FromAt, ToAt: params.ToAt, QName: params.QName,
				CursorTime: pgconv.PgRequiredTimestamp(pagination.FirstPageTime(false)), CursorID: pgconv.PgUUID(uuid.Nil), PageSize: contactMobileCap,
			})
			if err != nil {
				return err
			}
			for _, row := range rows {
				if v := contactView(row); slices.Contains(states, "") || slices.Contains(states, v.State) {
					out = append(out, v)
				}
			}
			// a handful of holders: the sort and the cursor are applied to them here, whatever the sort
			slices.SortFunc(out, func(a, b query.UnverifiedContactView) int { return compareContacts(a, b, sort) })
			if cursor.ID != "" {
				after := query.ContactResume{At: cursor.SortValue, ID: cursor.ID}
				out = slices.DeleteFunc(out, func(v query.UnverifiedContactView) bool { return !beforeInSort(after, contactKey(v, sort), desc) })
			}
			out = out[:min(len(out), limit)]
			return markViews(ctx, q, out)
		}
		for _, state := range states {
			params.State = pgconv.ZeroToNil(state)
			var rows []db.ListContactsNewestRow
			var err error
			switch {
			case sort.Key == query.SortContactCallbackAt:
				var byCallback []db.ListContactsByCallbackRow
				byCallback, err = q.ListContactsByCallback(ctx, db.ListContactsByCallbackParams(params))
				for _, row := range byCallback {
					rows = append(rows, db.ListContactsNewestRow(row))
				}
			case desc:
				rows, err = q.ListContactsNewest(ctx, params)
			default:
				var oldest []db.ListContactsOldestRow
				oldest, err = q.ListContactsOldest(ctx, db.ListContactsOldestParams(params))
				for _, row := range oldest {
					rows = append(rows, db.ListContactsNewestRow(row))
				}
			}
			if err != nil {
				return err
			}
			views, end := walkResult(rows, sort, limit)
			out = append(out, views...)
			if end != nil && (horizon == nil || beforeInSort(*end, *horizon, desc)) {
				horizon = end
			}
		}
		return markViews(ctx, q, out)
	})
	if err != nil {
		return query.ContactScan{}, fmt.Errorf("unverified contacts reader: list: %w", err)
	}
	if len(states) > 1 { // each state's rows are in order; the merge of them is too, cut at the horizon and to the page
		slices.SortFunc(out, func(a, b query.UnverifiedContactView) int { return compareContacts(a, b, sort) })
	}
	if horizon != nil {
		out = slices.DeleteFunc(out, func(v query.UnverifiedContactView) bool { return beforeInSort(*horizon, contactKey(v, sort), desc) })
	}
	out = out[:min(len(out), limit)]
	if horizon != nil && len(out) < limit {
		return query.ContactScan{Rows: out, Resume: horizon}, nil
	}
	return query.ContactScan{Rows: out}, nil
}

// walkResult reads one budgeted walk's rows (the matches, and the last row scanned): the matching contacts, and the key the walk
// stopped at when it did not reach the end of the index, nil when it did. A walk that filled its page ended at its last match; one that
// read its whole budget ended at the last row it scanned (the row flagged is_last).
func walkResult(rows []db.ListContactsNewestRow, sort listquery.Sort, limit int) ([]query.UnverifiedContactView, *query.ContactResume) {
	var views []query.UnverifiedContactView
	for _, row := range rows {
		if row.Matched {
			views = append(views, contactView(listRowContact(row)))
		}
	}
	switch {
	case len(views) >= limit:
		end := contactKey(views[len(views)-1], sort)
		return views, &end
	case len(rows) > 0 && rows[len(rows)-1].IsLast && rows[len(rows)-1].Scanned >= contactScanBudget:
		end := contactKey(contactView(listRowContact(rows[len(rows)-1])), sort)
		return views, &end
	}
	return views, nil
}

// contactKey is the sort's key of a contact: its value (created_at, or the callback time) and its id.
func contactKey(v query.UnverifiedContactView, sort listquery.Sort) query.ContactResume {
	at := v.CreatedAt
	if sort.Key == query.SortContactCallbackAt && v.CallbackAt != nil {
		at = *v.CallbackAt
	}
	return query.ContactResume{At: at, ID: v.ID}
}

// beforeInSort reports whether key a comes before key b in the sort's order (descending reverses it).
func beforeInSort(a, b query.ContactResume, desc bool) bool {
	c := cmp.Or(a.At.Compare(b.At), strings.Compare(a.ID, b.ID))
	if desc {
		return c > 0
	}
	return c < 0
}

// GetContact answers one contact with the others that hold its mobile number and its number of calls.
func (r *UnverifiedContactReader) GetContact(ctx context.Context, id unverifiedcontact.ID) (query.ContactDetail, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return query.ContactDetail{}, query.ErrContactNotFound
	}
	var d query.ContactDetail
	err = r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetUnverifiedContactByID(ctx, pgconv.PgUUID(uid))
		if errors.Is(err, pgx.ErrNoRows) {
			return query.ErrContactNotFound
		}
		if err != nil {
			return err
		}
		d = contactDetail(row)
		mark, err := doNotContactOf(ctx, q, row.MobileE164)
		if err != nil {
			return err
		}
		d.DoNotContact = mark.On
		if mark.Version > 0 { // a number never marked has no entry
			d.DoNotContactMark = query.ContactDNC{On: mark.On, Reason: mark.Reason, SetAt: &mark.SetAt, SetByID: mark.SetBy.String()}
		}
		holders, err := q.ListMobileHolders(ctx, db.ListMobileHoldersParams{Mobile: row.MobileE164, ExceptID: pgconv.PgUUID(uid)})
		if err != nil {
			return err
		}
		for _, h := range holders {
			d.Duplicates = append(d.Duplicates, unverifiedcontact.Holder{
				Kind: unverifiedcontact.HolderKind(h.Kind), ID: uuidStringIfValid(h.ID), State: h.State, At: pgconv.TimeFromPg(h.At),
			})
		}
		n, err := q.CountContactCalls(ctx, pgconv.PgUUID(uid))
		d.CallsCount = int(n)
		return err
	})
	if err != nil {
		if errors.Is(err, query.ErrContactNotFound) {
			return query.ContactDetail{}, err
		}
		return query.ContactDetail{}, fmt.Errorf("unverified contacts reader: get: %w", err)
	}
	return d, nil
}

// ListContactCalls answers up to limit of the contact's calls in the sort after the cursor.
func (r *UnverifiedContactReader) ListContactCalls(
	ctx context.Context, id unverifiedcontact.ID, sort listquery.Sort, cursor pagination.Cursor, limit int,
) ([]query.ContactCall, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, query.ErrContactNotFound
	}
	desc := sort.Desc()
	t, _, cid := bound(cursor, desc)
	var out []query.ContactCall
	err = r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if _, err := q.GetUnverifiedContactByID(ctx, pgconv.PgUUID(uid)); errors.Is(err, pgx.ErrNoRows) {
			return query.ErrContactNotFound
		} else if err != nil {
			return err
		}
		params := db.ListContactCallsNewestParams{
			ContactID: pgconv.PgUUID(uid), CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(cid), PageSize: pageLimit(limit),
		}
		var rows []db.PlatformVerificationCall
		var err error
		if desc {
			rows, err = q.ListContactCallsNewest(ctx, params)
		} else {
			rows, err = q.ListContactCallsOldest(ctx, db.ListContactCallsOldestParams(params))
		}
		if err != nil {
			return err
		}
		for _, c := range rows {
			out = append(out, query.ContactCall{
				ID: uuidStringIfValid(c.ID), Outcome: c.OutcomeCode, Notes: c.Notes,
				CallbackStartAt: pgconv.TimePtrFromPg(c.CallbackWindowStartAt), CallbackEndAt: pgconv.TimePtrFromPg(c.CallbackWindowEndAt),
				LoggedAt: pgconv.TimeFromPg(c.LoggedAt), LoggedByMembership: uuidStringIfValid(c.LoggedByMembershipID),
			})
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, query.ErrContactNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("unverified contacts reader: calls: %w", err)
	}
	return out, nil
}

func contactView(row db.PlatformUnverifiedContact) query.UnverifiedContactView {
	return query.UnverifiedContactView{
		ID: uuidStringIfValid(row.ID), State: row.State, ContactName: row.ContactName, MobileE164: row.MobileE164, City: row.City,
		StateGeo: row.StateGeo, CreatedAt: pgconv.TimeFromPg(row.CreatedAt), CreatedByMembershipID: uuidStringIfValid(row.CreatedByMembershipID),
		CallbackAt: pgconv.TimePtrFromPg(row.BusyCallbackAt), CallbackEndAt: pgconv.TimePtrFromPg(row.BusyCallbackEndAt),
	}
}

func contactDetail(row db.PlatformUnverifiedContact) query.ContactDetail {
	return query.ContactDetail{
		UnverifiedContactView: contactView(row), RejectionReason: row.RejectionReason, Email: row.Email, Pincode: row.Pincode,
		District: row.District, Street: row.Street, HasDrugLicence: row.HasDrugLicence, HasGst: row.HasGst, GstNumber: row.GstNumber,
		HasPan: row.HasPan, PanNumber: row.PanNumber, BusinessType: row.BusinessType, MedicineSystem: row.MedicineSystem,
		ProductRanges: row.ProductRanges, DosageForms: row.DosageForms, OrderValue: row.OrderValue, BuyTimeline: row.BuyTimeline,
		PlatformLeadID: uuidStringIfValid(row.PlatformLeadID), VerifiedAt: pgconv.TimePtrFromPg(row.VerifiedAt),
		RejectedAt: pgconv.TimePtrFromPg(row.RejectedAt),
	}
}

// compareContacts orders two contacts as the sort does: by its value, then by id the same way.
func compareContacts(a, b query.UnverifiedContactView, sort listquery.Sort) int {
	at, bt := a.CreatedAt, b.CreatedAt
	if sort.Key == query.SortContactCallbackAt && a.CallbackAt != nil && b.CallbackAt != nil {
		at, bt = *a.CallbackAt, *b.CallbackAt
	}
	c := cmp.Or(at.Compare(bt), strings.Compare(a.ID, b.ID))
	if sort.Desc() {
		return -c
	}
	return c
}

// markViews sets the do-not-contact flag of a page of contacts from the register, in one read of the numbers they hold (the
// list statements stay one ordered walk of their index; the register is read by its primary key for the page only).
func markViews(ctx context.Context, q *db.Queries, views []query.UnverifiedContactView) error {
	if len(views) == 0 {
		return nil
	}
	mobiles := make([]string, 0, len(views))
	for _, v := range views {
		mobiles = append(mobiles, v.MobileE164)
	}
	rows, err := q.ListDoNotContactNumbers(ctx, mobiles)
	if err != nil {
		return fmt.Errorf("do not contact numbers: %w", err)
	}
	marked := make(map[string]bool, len(rows))
	for _, row := range rows {
		marked[row.MobileE164] = row.Marked
	}
	for i := range views {
		views[i].DoNotContact = marked[views[i].MobileE164]
	}
	return nil
}

// listRowContact is the contact columns of a list row (the row adds the walk's flags).
func listRowContact(r db.ListContactsNewestRow) db.PlatformUnverifiedContact {
	return db.PlatformUnverifiedContact{
		ID: r.ID, State: r.State, RejectionReason: r.RejectionReason, BusyCallbackAt: r.BusyCallbackAt, BusyCallbackEndAt: r.BusyCallbackEndAt,
		PlatformLeadID: r.PlatformLeadID, ContactName: r.ContactName, MobileE164: r.MobileE164, Email: r.Email, Pincode: r.Pincode, City: r.City,
		District: r.District, StateGeo: r.StateGeo, Street: r.Street, HasDrugLicence: r.HasDrugLicence, HasGst: r.HasGst, GstNumber: r.GstNumber,
		HasPan: r.HasPan, PanNumber: r.PanNumber, BusinessType: r.BusinessType, MedicineSystem: r.MedicineSystem, ProductRanges: r.ProductRanges,
		DosageForms: r.DosageForms, OrderValue: r.OrderValue, BuyTimeline: r.BuyTimeline, CreatedAt: r.CreatedAt,
		CreatedByMembershipID: r.CreatedByMembershipID, VerifiedAt: r.VerifiedAt, VerifiedByMembershipID: r.VerifiedByMembershipID,
		RejectedAt: r.RejectedAt, RejectedByMembershipID: r.RejectedByMembershipID, ContactNameKey: r.ContactNameKey, CityKey: r.CityKey,
	}
}
