// Package stockcount is a physical stock count: the members enter what is on the shelf, and another
// member posts the differences as adjustments.
package stockcount

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// ID identifies a stock count.
type ID string

func (id ID) String() string { return string(id) }

// State is where a count stands. Posted and cancelled are final.
type State string

// The states of a count.
const (
	Open      State = "open"
	Submitted State = "submitted"
	Posted    State = "posted"
	Cancelled State = "cancelled"
)

// IsValid reports a known state.
func (s State) IsValid() bool {
	switch s {
	case Open, Submitted, Posted, Cancelled:
		return true
	}
	return false
}

const (
	// MaxLines bounds the batches of one count.
	MaxLines = 5000
	// MaxCounted bounds one counted quantity, so differences cannot overflow.
	MaxCounted = 1_000_000_000_000
	// MaxReason bounds the reason a count is returned for.
	MaxReason = 500
)

// ErrNotFound is returned for a count the company does not have.
var ErrNotFound = errs.New(errs.KindNotFound, "stock_count", "stock count not found")

var (
	// ErrLineNotFound refuses a batch the count does not list.
	ErrLineNotFound = errs.New(errs.KindNotFound, "stock_count", "the batch is not on this count")
	// ErrInvalid is a count or decision that breaks a rule.
	ErrInvalid = errs.New(errs.KindInvalidInput, "stock_count", "invalid stock count")
	// ErrWrongState refuses an action the count's state does not allow.
	ErrWrongState = errs.New(errs.KindConflict, "stock_count", "the count is not in a state that allows this")
	// ErrInProgress refuses a second count while one is open or submitted: both would post the same difference.
	ErrInProgress = errs.New(errs.KindConflict, "stock_count", "another stock count is in progress")
	// ErrOwnCount refuses the submitter posting or returning their own count.
	ErrOwnCount = errs.New(errs.KindPermissionDenied, "stock_count", "another member must decide the count you submitted")
)

// Tally is one counted line: what the books held when the count was entered, what was found and by whom.
type Tally struct {
	SystemQty int64
	Counted   int64
	CountedBy memberid.ID
}

// Line is one batch of a count. Tally is nil until someone enters a quantity.
type Line struct {
	BatchID batch.ID
	Tally   *Tally
}

// Difference is counted less system quantity; 0 for an uncounted line.
func (l Line) Difference() int64 {
	if l.Tally == nil {
		return 0
	}
	return l.Tally.Counted - l.Tally.SystemQty
}

// Count is one stock count.
type Count struct {
	s       Snapshot
	changed []batch.ID
}

// Snapshot is the stored form of a [Count].
type Snapshot struct {
	ID           ID
	TenantID     tenancy.ID
	State        State
	StartedBy    memberid.ID
	StartedAt    time.Time
	SubmittedBy  memberid.ID
	SubmittedAt  time.Time
	PostedBy     memberid.ID
	PostedAt     time.Time
	CancelledBy  memberid.ID
	CancelledAt  time.Time
	ReturnReason string
	Lines        []Line
}

// New opens a count with one uncounted line per batch.
func New(id ID, tenantID tenancy.ID, actor memberid.ID, batches []batch.ID, now time.Time) (*Count, error) {
	switch {
	case id == "" || tenantID == "" || actor == "":
		return nil, fmt.Errorf("%w: id, tenant and member are required", ErrInvalid)
	case len(batches) == 0:
		return nil, fmt.Errorf("%w: no batch has stock on hand", ErrInvalid)
	case len(batches) > MaxLines:
		return nil, fmt.Errorf("%w: more than %d batches have stock on hand", ErrInvalid, MaxLines)
	}
	lines := make([]Line, len(batches))
	for i, b := range batches {
		lines[i] = Line{BatchID: b}
	}
	return &Count{s: Snapshot{ID: id, TenantID: tenantID, State: Open, StartedBy: actor, StartedAt: now.UTC(), Lines: lines}}, nil
}

// UnmarshalCountFromDB rehydrates a stored count.
func UnmarshalCountFromDB(s Snapshot) *Count { return &Count{s: s} }

// Snapshot returns the stored form.
func (c *Count) Snapshot() Snapshot {
	s := c.s
	s.Lines = slices.Clone(s.Lines)
	return s
}

// ID returns the count id.
func (c *Count) ID() ID { return c.s.ID }

// Changed returns the lines entered since the count was loaded.
func (c *Count) Changed() []Line {
	out := make([]Line, 0, len(c.changed))
	for _, l := range c.s.Lines {
		if slices.Contains(c.changed, l.BatchID) {
			out = append(out, l)
		}
	}
	return out
}

// Differences returns the lines to adjust, ordered by batch id: the order stock rows are locked in.
func (c *Count) Differences() []Line {
	out := make([]Line, 0)
	for _, l := range c.s.Lines {
		if l.Difference() != 0 {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(a, b Line) int { return cmp.Compare(a.BatchID, b.BatchID) })
	return out
}

// Record enters what was found of a batch while the books held systemQty. A later entry replaces it.
func (c *Count) Record(actor memberid.ID, batchID batch.ID, systemQty, counted int64) error {
	if c.s.State != Open {
		return fmt.Errorf("%w: it is %s", ErrWrongState, c.s.State)
	}
	if counted < 0 || counted > MaxCounted {
		return fmt.Errorf("%w: counted must be between 0 and %d", ErrInvalid, int64(MaxCounted))
	}
	i := slices.IndexFunc(c.s.Lines, func(l Line) bool { return l.BatchID == batchID })
	if i < 0 {
		return fmt.Errorf("%w: batch %s", ErrLineNotFound, batchID)
	}
	c.s.Lines[i].Tally = &Tally{SystemQty: systemQty, Counted: counted, CountedBy: actor}
	c.changed = append(c.changed, batchID)
	return nil
}

// Submit hands the count to an approver. Uncounted lines stay as they are and are never adjusted.
func (c *Count) Submit(actor memberid.ID, now time.Time) error {
	if c.s.State != Open {
		return fmt.Errorf("%w: it is %s", ErrWrongState, c.s.State)
	}
	if !slices.ContainsFunc(c.s.Lines, func(l Line) bool { return l.Tally != nil }) {
		return fmt.Errorf("%w: enter at least one quantity first", ErrInvalid)
	}
	c.s.State, c.s.SubmittedBy, c.s.SubmittedAt, c.s.ReturnReason = Submitted, actor, now.UTC(), ""
	return nil
}

// Return sends a submitted count back to be corrected.
func (c *Count) Return(actor memberid.ID, reason string) error {
	if err := c.decidable(actor); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n == 0 || n > MaxReason {
		return fmt.Errorf("%w: a reason of 1 to %d characters is required", ErrInvalid, MaxReason)
	}
	c.s.State, c.s.SubmittedBy, c.s.SubmittedAt, c.s.ReturnReason = Open, "", time.Time{}, reason
	return nil
}

// Post closes the count; the caller applies [Count.Differences] in the same transaction.
func (c *Count) Post(actor memberid.ID, now time.Time) error {
	if err := c.decidable(actor); err != nil {
		return err
	}
	c.s.State, c.s.PostedBy, c.s.PostedAt = Posted, actor, now.UTC()
	return nil
}

// Cancel abandons a count that is not yet posted.
func (c *Count) Cancel(actor memberid.ID, now time.Time) error {
	if c.s.State != Open && c.s.State != Submitted {
		return fmt.Errorf("%w: it is %s", ErrWrongState, c.s.State)
	}
	c.s.State, c.s.CancelledBy, c.s.CancelledAt = Cancelled, actor, now.UTC()
	return nil
}

func (c *Count) decidable(actor memberid.ID) error {
	if c.s.State != Submitted {
		return fmt.Errorf("%w: it is %s", ErrWrongState, c.s.State)
	}
	if actor == c.s.SubmittedBy {
		return ErrOwnCount
	}
	return nil
}

// Repository stores counts.
type Repository interface {
	// Add stores a new count with its lines, or returns [ErrInProgress].
	Add(ctx context.Context, c *Count) error
	// UpdateByID locks the count, then saves its header and [Count.Changed] when fn says so.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Count) (bool, error)) error
}
