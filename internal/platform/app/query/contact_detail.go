package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ErrContactNotFound is a contact that does not exist (HTTP 404).
var ErrContactNotFound = errors.New("query: contact not found")

// ContactDetail is everything staff see of one contact, personal data included (the supply console is platform staff only):
// the form, the state, the do-not-contact mark, who else holds the mobile number, how many calls were logged and the lead
// it became.
type ContactDetail struct {
	UnverifiedContactView
	RejectionReason     string
	RejectionReasonCode string
	Email               string
	Pincode             string
	District            string
	Street              string
	HasDrugLicence      bool
	HasGst              bool
	GstNumber           string
	HasPan              bool
	PanNumber           string
	BusinessType        string
	MedicineSystem      string
	ProductRanges       []string
	DosageForms         []string
	OrderValue          string
	BuyTimeline         string
	PlatformLeadID      string
	// Publishing is true while the contact has the id of a lead the publish step has not written yet.
	Publishing       bool
	VerifiedAt       *time.Time
	RejectedAt       *time.Time
	DoNotContactMark ContactDNC
	Duplicates       []unverifiedcontact.Holder
	DuplicatesMore   bool // the number has holders past the MaxContactDuplicates listed
	CallsCount       int
}

// ContactDNC is the do-not-contact mark as staff read it.
type ContactDNC struct {
	On      bool
	Reason  string
	SetAt   *time.Time
	SetByID string
}

// ContactCall is one logged call.
type ContactCall struct {
	ID                 string
	Outcome            string
	Notes              string
	CallbackStartAt    *time.Time
	CallbackEndAt      *time.Time
	LoggedAt           time.Time
	LoggedByMembership string
	// ConsentGiven is the call's answer to the consent question; nil when it did not ask.
	ConsentGiven *bool
}

// SortCallLoggedAt is the sort key of a contact's calls (its OpenAPI enum values are "logged_at:desc" and "logged_at:asc").
const SortCallLoggedAt = "logged_at"

// ContactReader is the read side of one contact and its calls, declared with its consumers. Both answer
// [ErrContactNotFound] for a contact that does not exist.
type ContactReader interface {
	GetContact(ctx context.Context, id unverifiedcontact.ID) (ContactDetail, error)
	ListContactCalls(ctx context.Context, id unverifiedcontact.ID, sort listquery.Sort, cursor pagination.Cursor, limit int) ([]ContactCall, error)
}

// GetContactDetailHandler answers one contact.
type GetContactDetailHandler struct{ reader ContactReader }

// NewGetContactDetailHandler wires the handler.
func NewGetContactDetailHandler(reader ContactReader) GetContactDetailHandler {
	return GetContactDetailHandler{reader: reader}
}

// Handle answers the contact or [ErrContactNotFound].
func (h GetContactDetailHandler) Handle(ctx context.Context, id unverifiedcontact.ID) (ContactDetail, error) {
	d, err := h.reader.GetContact(ctx, id)
	if err != nil {
		return ContactDetail{}, fmt.Errorf("get contact: %w", err)
	}
	return d, nil
}

// ListContactCallsQuery is one page request of one contact's calls.
type ListContactCallsQuery struct {
	ContactID unverifiedcontact.ID
	Sort      listquery.Sort
	Cursor    pagination.Cursor
	PageSize  int
}

// ListContactCallsHandler pages a contact's calls.
type ListContactCallsHandler struct{ reader ContactReader }

// NewListContactCallsHandler wires the handler.
func NewListContactCallsHandler(reader ContactReader) ListContactCallsHandler {
	return ListContactCallsHandler{reader: reader}
}

// Handle answers one page, newest call first unless the sort says otherwise.
func (h ListContactCallsHandler) Handle(ctx context.Context, q ListContactCallsQuery) (pagination.Page[ContactCall], error) {
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.reader.ListContactCalls(ctx, q.ContactID, q.Sort, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ContactCall]{}, fmt.Errorf("list contact calls: %w", err)
	}
	return pagination.BuildPage(rows, size, func(c ContactCall) pagination.Cursor {
		return pagination.Cursor{Key: q.Sort.String(), SortValue: c.LoggedAt, ID: c.ID, Bind: ContactCallsCursorBind(q.ContactID)}
	})
}

// The sorts of the supply console's lists as values, for the readers' callers that do not parse a request.
var (
	ContactSortOldest     = listquery.Sort{Key: SortContactCreatedAt, Dir: listquery.Asc}
	ContactSortNewest     = listquery.Sort{Key: SortContactCreatedAt, Dir: listquery.Desc}
	ContactSortByCallback = listquery.Sort{Key: SortContactCallbackAt, Dir: listquery.Asc}
	ContactCallSortNewest = listquery.Sort{Key: SortCallLoggedAt, Dir: listquery.Desc}
	ContactCallSortOldest = listquery.Sort{Key: SortCallLoggedAt, Dir: listquery.Asc}
)

// MaxContactDuplicates is how many other holders of a contact's number the detail lists (the oldest); past it DuplicatesMore is set. A number
// held hundreds of times (a mistyped number across an import) must not make one record read as long as the import.
const MaxContactDuplicates = 50

// ContactCallsCursorBind is what a contact's calls cursors are bound to besides the sort: the list and the contact, so a cursor of another list or
// another contact's calls is refused (invalid_cursor).
func ContactCallsCursorBind(contact unverifiedcontact.ID) string {
	return "platform.contact_calls|" + contact.String()
}
