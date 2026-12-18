package adapters

//go:generate go run ./contactsqlgen/gen

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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

// contactScanBudget is the LIST SCAN BUDGET of the contact list: the most index rows ONE list request walks, whatever the filters keep
// (a request with several state walks splits it between them). A read of the list is a walk of ONE ordered index with the filters it does
// not serve as residuals, so a filter that keeps few rows would otherwise read the table to find a page. 1,000 is the read that is always
// cheap and rarely short: a thousand LIMIT 1 seeks, each one descent of an index of a few levels (so about a thousand index entries read and
// some thousands of buffer hits, not a handful of pages), measured at 2.5 ms warm over the 230,000-row gate table, with at most as many heap
// fetches behind them when the visibility map is stale; cold reads were not measured, and the descents are the part a cold cache pays most for,
// so a request holds a connection for long only when the index is cold; and at a match rate of one row in twenty a page
// of fifty still fills in one read. A read that spends the budget before the page fills answers the rows it found, even none, with
// more=true and a cursor on the last key it scanned (DynamoDB's FilterExpression and LastEvaluatedKey, the same trade: bounded work per
// request for a page that may be short). It reads one row more than the budget to know the index goes on; that row is not returned and not
// part of the cursor.
const contactScanBudget = 1000

// contactWalk is one budgeted walk of the list: the walk the created_at statements select, the state a state walk reads, the scan budget it
// is given and whether any filter is left over it as a residual (a walk with none keeps every row it reads, so it stops at the page).
type contactWalk struct {
	selector string // "all", "state", "state_geo", "city" or "mobile": the walk of the created_at statements
	state    string
	budget   int
	residual bool
}

// planContactWalks chooses the walks of one list request. Each walk reads ONE ordered index, whose own equality, the created range and the
// keyset are its conditions; every other filter is a residual, so the rows it reads are index rows, not rows that passed filters.
// The created_at sorts pick the first of a number (idx_uvc_mobile_created), a city (idx_uvc_city_created), a geo state
// (idx_uvc_state_geo_created), a state (its partial index idx_uvc_<state>_created, one walk per state; the budget is split across them, so a
// request reads at most contactScanBudget rows in all) and the whole table (idx_uvc_created); the callback queue walks idx_uvc_callback and a
// name search idx_uvc_name_key.
func planContactWalks(sort listquery.Sort, f query.ContactFilter) ([]contactWalk, error) {
	switch sort.Key {
	case query.SortContactCallbackAt:
		return planCallbackWalk(f)
	case query.SortContactName:
		return planNameWalk(f)
	}
	return planCreatedWalks(f), nil
}

// planCallbackWalk plans the callback queue: the busy contacts with a callback, walked in idx_uvc_callback.
func planCallbackWalk(f query.ContactFilter) ([]contactWalk, error) {
	if f.QMobile != "" {
		return nil, errors.New("a number search is read in the created_at order")
	}
	// the queue lists the busy contacts: a state filter without busy lists nothing (the HTTP view refuses it, so no walk is planned), and
	// one with it is no residual (every row of the walk is busy)
	if len(f.States) > 0 && !slices.Contains(f.States, string(unverifiedcontact.StateBusy)) {
		return nil, nil
	}
	hasRange := f.From != nil || f.To != nil
	return []contactWalk{{selector: "all", budget: contactScanBudget, residual: f.StateGeo != "" || f.City != "" || hasRange || f.QName != ""}}, nil
}

// planNameWalk plans a name search, in name order: the prefix range of idx_uvc_name_key.
func planNameWalk(f query.ContactFilter) ([]contactWalk, error) {
	if f.QName == "" {
		return nil, errors.New("the name order is the order of a name search")
	}
	hasRange := f.From != nil || f.To != nil
	return []contactWalk{{selector: "all", budget: contactScanBudget,
		residual: len(f.States) > 0 || f.StateGeo != "" || f.City != "" || hasRange || f.CallbackDue}}, nil
}

// planCreatedWalks plans the created_at sorts: the first index of a number, a city, a geo state, a state (one walk each), or the whole table.
func planCreatedWalks(f query.ContactFilter) []contactWalk {
	rest := f.QName != "" || f.CallbackDue // the residuals every created_at walk has
	switch {
	case f.QMobile != "":
		return []contactWalk{{selector: "mobile", budget: contactScanBudget, residual: len(f.States) > 0 || f.StateGeo != "" || f.City != "" || rest}}
	case f.City != "":
		return []contactWalk{{selector: "city", budget: contactScanBudget, residual: len(f.States) > 0 || f.StateGeo != "" || rest}}
	case f.StateGeo != "":
		return []contactWalk{{selector: "state_geo", budget: contactScanBudget, residual: len(f.States) > 0 || rest}}
	case len(f.States) > 0:
		walks := make([]contactWalk, 0, len(f.States))
		for _, s := range f.States {
			walks = append(walks, contactWalk{selector: "state", state: s, budget: contactScanBudget / len(f.States), residual: rest})
		}
		return walks
	}
	return []contactWalk{{selector: "all", budget: contactScanBudget, residual: rest}}
}

// walkRow is a row of a walk: the key it stands at in every sort, and the walk's flags. The walks answer keys; the page's rows are read by id.
type walkRow = db.ListContactsOldestRow

// ListContacts answers the contacts in the sort after the cursor, limit at most, and where its read stopped at the scan budget the key
// to resume after. The walks are [planContactWalks]'s: usually one; a request that names several states reads one walk per state and
// the walks merge: the page is complete only up to the earliest key a walk that did not reach the end of its index stopped at, so the rows
// beyond it are dropped and read again by the next page. The walks answer keys only (they are index-only scans); the rows of the page
// are then read from the table by id.
func (r *UnverifiedContactReader) ListContacts(
	ctx context.Context, sort listquery.Sort, f query.ContactFilter, cursor pagination.Cursor, limit int,
) (query.ContactScan, error) {
	desc := sort.Desc()
	walks, err := planContactWalks(sort, f)
	if err != nil {
		return query.ContactScan{}, fmt.Errorf("unverified contacts reader: list: %w", err)
	}
	var hits []query.ContactResume
	var horizon *query.ContactResume // the earliest key (in the sort's order) a walk that did not reach the index's end stopped at
	var out []query.UnverifiedContactView
	err = r.tx.JoinTxPgxPlatformSnapshot(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := pg.SetCustomPlansOnTx(ctx, tx); err != nil {
			return err
		}
		q := r.q.WithTx(tx)
		for _, w := range walks {
			rows, err := readWalk(ctx, q, sort, f, cursor, limit, w)
			if err != nil {
				return err
			}
			found, end := walkResult(rows, sort, limit, w.budget)
			hits = append(hits, found...)
			if end != nil && (horizon == nil || beforeInSort(*end, *horizon, desc)) {
				horizon = end
			}
		}
		slices.SortFunc(hits, func(a, b query.ContactResume) int { return compareKeys(a, b, desc) })
		if horizon != nil {
			hits = slices.DeleteFunc(hits, func(k query.ContactResume) bool { return beforeInSort(*horizon, k, desc) })
		}
		hits = hits[:min(len(hits), limit)]
		var err error
		if out, hits, err = readPage(ctx, q, hits); err != nil {
			return err
		}
		return markViews(ctx, q, out)
	})
	if err != nil {
		return query.ContactScan{}, fmt.Errorf("unverified contacts reader: list: %w", err)
	}
	if horizon != nil && len(out) < limit {
		return query.ContactScan{Rows: out, Resume: horizon, Keys: hits}, nil
	}
	return query.ContactScan{Rows: out, Keys: hits}, nil
}

// readPage reads the contacts of the keys, in the keys' order, and answers the keys of the rows it found.
func readPage(ctx context.Context, q *db.Queries, hits []query.ContactResume) ([]query.UnverifiedContactView, []query.ContactResume, error) {
	if len(hits) == 0 {
		return nil, nil, nil
	}
	ids := make([]pgtype.UUID, 0, len(hits))
	for _, k := range hits {
		id, err := uuid.Parse(k.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("a walk answered the id %q: %w", k.ID, err)
		}
		ids = append(ids, pgconv.PgUUID(id))
	}
	rows, err := q.ListContactsByIDs(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]query.UnverifiedContactView, len(rows))
	for _, row := range rows {
		v := contactView(row)
		byID[v.ID] = v
	}
	out := make([]query.UnverifiedContactView, 0, len(hits))
	keys := make([]query.ContactResume, 0, len(hits))
	for _, k := range hits {
		// one snapshot reads the walk and the page, and a contact is never deleted: every key has its row
		if v, ok := byID[k.ID]; ok {
			out = append(out, v)
			keys = append(keys, k)
		}
	}
	return out, keys, nil
}

// readWalk runs the statement of the sort for one walk and answers its rows in the type of the created_at statement (the four share their columns).
func readWalk(
	ctx context.Context, q *db.Queries, sort listquery.Sort, f query.ContactFilter, cursor pagination.Cursor, limit int, w contactWalk,
) ([]walkRow, error) {
	var states []string
	if w.selector != "state" && sort.Key != query.SortContactCallbackAt && len(f.States) > 0 { // a state walk's equality is its own; the other walks leave the states as a residual
		states = f.States
	}
	stateGeo, city, mobile, qName := pgconv.ZeroToNil(f.StateGeo), pgconv.ZeroToNil(f.City), pgconv.ZeroToNil(f.QMobile), pgconv.ZeroToNil(f.QName)
	from, to, now := pgconv.PgTimestampPtr(f.From), pgconv.PgTimestampPtr(f.To), pgconv.PgRequiredTimestamp(f.NowAt)
	budget, size := int32(w.budget), pageLimit(limit) //nolint:gosec // G115: a walk's budget is at most contactScanBudget
	var rows []walkRow
	switch sort.Key {
	case query.SortContactName:
		text := ""
		if cursor.Text != nil {
			text = *cursor.Text
		}
		byName, err := q.ListContactsByName(ctx, db.ListContactsByNameParams{
			States: states, StateGeo: stateGeo, City: city, FromAt: from, ToAt: to, CallbackDue: f.CallbackDue, NowAt: now, ScanBudget: budget,
			QName: f.QName, CursorText: text, CursorID: pgconv.PgUUID(cursorID(cursor)), HasResidual: w.residual, PageSize: size,
		})
		for _, row := range byName {
			rows = append(rows, walkRow(row))
		}
		return rows, err
	case query.SortContactCallbackAt:
		t, _, id := bound(cursor, false)
		byCallback, err := q.ListContactsByCallback(ctx, db.ListContactsByCallbackParams{
			States: states, StateGeo: stateGeo, City: city, FromAt: from, ToAt: to, QName: qName, ScanBudget: budget, CallbackDue: f.CallbackDue,
			NowAt: now, CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), HasResidual: w.residual, PageSize: size,
		})
		for _, row := range byCallback {
			rows = append(rows, walkRow(row))
		}
		return rows, err
	}
	desc := sort.Desc()
	t, _, id := bound(cursor, desc)
	params := db.ListContactsNewestParams{
		States: states, StateGeo: stateGeo, City: city, CallbackDue: f.CallbackDue, NowAt: now, QName: qName, ScanBudget: budget,
		Walk: w.selector, WalkState: pgconv.ZeroToNil(w.state), Mobile: mobile, FromAt: from, ToAt: to,
		CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), HasResidual: w.residual, PageSize: size,
	}
	if !desc {
		return q.ListContactsOldest(ctx, db.ListContactsOldestParams(params))
	}
	newest, err := q.ListContactsNewest(ctx, params)
	for _, row := range newest {
		rows = append(rows, walkRow(row))
	}
	return rows, err
}

// walkKey is the key of a walk's row in the sort.
func walkKey(row walkRow, sort listquery.Sort) query.ContactResume {
	id := uuidStringIfValid(row.ID)
	switch sort.Key {
	case query.SortContactName:
		return query.ContactResume{Text: deref(row.ContactNameKey), ID: id}
	case query.SortContactCallbackAt:
		return query.ContactResume{At: pgconv.TimeFromPg(row.BusyCallbackAt), ID: id}
	}
	return query.ContactResume{At: pgconv.TimeFromPg(row.CreatedAt), ID: id}
}

// walkResult reads one budgeted walk's rows (the matches, and the last row scanned): the keys of the matching contacts, and the key the walk
// stopped at when it did not reach the end of the index, nil when it did. A walk that filled its page ended at its last match; one that
// read past its budget (the look-ahead row, which is not returned) ended at the last row it scanned within it (the row flagged is_last).
func walkResult(rows []walkRow, sort listquery.Sort, limit, budget int) ([]query.ContactResume, *query.ContactResume) {
	// the walk answers its rows as the recursion made them, each with its step number: the order is the walk's, not the statement's (which has no Sort)
	rows = slices.SortedFunc(slices.Values(rows), func(a, b walkRow) int { return cmp.Compare(a.N, b.N) })
	var keys []query.ContactResume
	for _, row := range rows {
		if row.Matched {
			keys = append(keys, walkKey(row, sort))
		}
	}
	switch {
	case len(keys) >= limit:
		end := keys[len(keys)-1]
		return keys, &end
	case len(rows) > 0 && rows[len(rows)-1].IsLast && rows[len(rows)-1].Scanned > int64(budget):
		end := walkKey(rows[len(rows)-1], sort)
		return keys, &end
	}
	return keys, nil
}

// compareKeys orders two keys as the sort does: by value, then by id the same way (descending reverses both); a key's unused values are zero.
func compareKeys(a, b query.ContactResume, desc bool) int {
	c := cmp.Or(a.At.Compare(b.At), strings.Compare(a.Text, b.Text), strings.Compare(a.ID, b.ID))
	if desc {
		return -c
	}
	return c
}

// beforeInSort reports whether key a comes before key b in the sort's order.
func beforeInSort(a, b query.ContactResume, desc bool) bool { return compareKeys(a, b, desc) < 0 }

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
		holders, err := q.ListMobileHolders(ctx, db.ListMobileHoldersParams{Mobile: row.MobileE164, ExceptID: pgconv.PgUUID(uid), MaxRows: query.MaxContactDuplicates + 1})
		if err != nil {
			return err
		}
		if d.DuplicatesMore = len(holders) > query.MaxContactDuplicates; d.DuplicatesMore {
			holders = holders[:query.MaxContactDuplicates]
		}
		for _, h := range holders {
			d.Duplicates = append(d.Duplicates, unverifiedcontact.Holder{
				Kind: unverifiedcontact.HolderKind(h.Kind), ID: uuidStringIfValid(h.ID), State: h.State, At: pgconv.TimeFromPg(h.At),
			})
		}
		if d.PlatformLeadID != "" {
			leadID, err := uuid.Parse(d.PlatformLeadID)
			if err != nil {
				return fmt.Errorf("parse platform lead id: %w", err)
			}
			published, err := q.PlatformLeadExists(ctx, pgconv.PgUUID(leadID))
			if err != nil {
				return err
			}
			d.Publishing = !published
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
				LoggedAt: pgconv.TimeFromPg(c.LoggedAt), LoggedByMembership: uuidStringIfValid(c.LoggedByMembershipID), ConsentGiven: c.ConsentGiven,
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
		NameKey: deref(row.ContactNameKey), StateGeo: row.StateGeo, CreatedAt: pgconv.TimeFromPg(row.CreatedAt), CreatedByMembershipID: uuidStringIfValid(row.CreatedByMembershipID),
		CallbackAt: pgconv.TimePtrFromPg(row.BusyCallbackAt), CallbackEndAt: pgconv.TimePtrFromPg(row.BusyCallbackEndAt),
	}
}

func contactDetail(row db.PlatformUnverifiedContact) query.ContactDetail {
	return query.ContactDetail{
		UnverifiedContactView: contactView(row), RejectionReason: row.RejectionReason, RejectionReasonCode: row.RejectionReasonCode, Email: row.Email, Pincode: row.Pincode,
		District: row.District, Street: row.Street, HasDrugLicence: row.HasDrugLicence, HasGst: row.HasGst, GstNumber: row.GstNumber,
		HasPan: row.HasPan, PanNumber: row.PanNumber, BusinessType: row.BusinessType, MedicineSystem: row.MedicineSystem,
		ProductRanges: row.ProductRanges, DosageForms: row.DosageForms, OrderValue: row.OrderValue, BuyTimeline: row.BuyTimeline,
		PlatformLeadID: uuidStringIfValid(row.PlatformLeadID), VerifiedAt: pgconv.TimePtrFromPg(row.VerifiedAt),
		RejectedAt: pgconv.TimePtrFromPg(row.RejectedAt),
	}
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
