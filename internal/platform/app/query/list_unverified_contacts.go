// Package query holds Platform CQRS query handlers: read-side handlers that
// project aggregate state into wire-shaped views. Per ADR 0047, handlers depend
// on domain repository interfaces; concrete pgx impls live in adapters/.
package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// The sort keys of the supply console's list of contacts (its OpenAPI enum values are "created_at:asc", "created_at:desc" and
// "callback_at:asc").
const (
	SortContactCreatedAt  = "created_at"
	SortContactCallbackAt = "callback_at"
)

// ContactFilter narrows the list of contacts; the zero value is no filter. From and To are instants, [From, To): the caller turns
// the dates of the request into the IST business days they name. QMobile is a mobile number in E.164 form and QName a
// lower-cased name prefix; at most one is set. NowAt is the instant "callback due" is judged at (the handler sets it).
type ContactFilter struct {
	States      []string
	CallbackDue bool
	StateGeo    string
	City        string // lower-cased
	From, To    *time.Time
	QMobile     string
	QName       string
	NowAt       time.Time
}

// UnverifiedContactView is the wire-shaped projection of a contact in the list. StateGeo disambiguates the geo state from the
// lifecycle State (mirrors the DB column rename).
type UnverifiedContactView struct {
	ID                    string
	State                 string // lifecycle: new | in_call | verified | rejected | busy
	ContactName           string
	MobileE164            string
	City                  string
	StateGeo              string // geo: Indian state name (e.g. "Maharashtra")
	CreatedAt             time.Time
	CreatedByMembershipID string
	DoNotContact          bool
	CallbackAt            *time.Time // the busy window, nil outside it
	CallbackEndAt         *time.Time
}

// ContactScan is what one read of the list found: up to limit contacts in the sort after the cursor, and, when the read stopped at its
// scan budget (or at a state's page) before the end of the list, Resume: the last key it scanned. A list read walks at most a fixed
// number of index rows (the LIST SCAN BUDGET), so a selective filter can leave a page short or empty while more rows follow; the page then
// resumes after Resume, the last key SCANNED, not the last row returned.
type ContactScan struct {
	Rows   []UnverifiedContactView
	Resume *ContactResume
}

// ContactResume is the key of the last row a list read scanned: the sort's value (created_at, or the callback time) and the id.
type ContactResume struct {
	At time.Time
	ID string
}

// ContactLister is the read side of the list, declared with its consumer: up to limit contacts in the sort after the cursor.
type ContactLister interface {
	ListContacts(ctx context.Context, sort listquery.Sort, f ContactFilter, cursor pagination.Cursor, limit int) (ContactScan, error)
}

// ListUnverifiedContactsQuery is one page request.
type ListUnverifiedContactsQuery struct {
	Sort     listquery.Sort
	Filter   ContactFilter
	Cursor   pagination.Cursor
	PageSize int
}

// ListUnverifiedContactsHandler returns a keyset-paginated page of unverified contacts. Platform-only at the HTTP layer.
type ListUnverifiedContactsHandler struct {
	reader ContactLister
	now    func() time.Time
}

// NewListUnverifiedContactsHandler wires the handler.
func NewListUnverifiedContactsHandler(reader ContactLister, now func() time.Time) ListUnverifiedContactsHandler {
	if now == nil {
		panic("query: NewListUnverifiedContactsHandler now required")
	}
	return ListUnverifiedContactsHandler{reader: reader, now: now}
}

// Handle fetches LIMIT+1 from the reader and builds the wire page; the cursor of the last row stands on the value of the sort. A read
// that stopped at its scan budget answers the short page it has with more=true and a cursor on the last key it scanned.
func (h ListUnverifiedContactsHandler) Handle(ctx context.Context, q ListUnverifiedContactsQuery) (pagination.Page[UnverifiedContactView], error) {
	size := pagination.ClampPageSize(q.PageSize)
	q.Filter.NowAt = h.now()
	scan, err := h.reader.ListContacts(ctx, q.Sort, q.Filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[UnverifiedContactView]{}, fmt.Errorf("list unverified contacts: %w", err)
	}
	if len(scan.Rows) <= size && scan.Resume != nil {
		// the read stopped at its scan budget before the page filled: a short, even empty, page, and the walk goes on after the last key scanned
		next, err := pagination.Encode(pagination.Cursor{Key: q.Sort.String(), SortValue: scan.Resume.At, ID: scan.Resume.ID})
		if err != nil {
			return pagination.Page[UnverifiedContactView]{}, fmt.Errorf("list unverified contacts: %w", err)
		}
		return pagination.Page[UnverifiedContactView]{Items: scan.Rows, HasMore: true, NextCursor: next}, nil
	}
	return pagination.BuildPage(scan.Rows, size, func(v UnverifiedContactView) pagination.Cursor {
		at := v.CreatedAt
		if q.Sort.Key == SortContactCallbackAt && v.CallbackAt != nil {
			at = *v.CallbackAt
		}
		return pagination.Cursor{Key: q.Sort.String(), SortValue: at, ID: v.ID}
	})
}
