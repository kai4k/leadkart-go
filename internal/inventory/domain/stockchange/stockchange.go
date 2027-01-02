// Package stockchange is a request to move stock by hand. Nothing moves until another member
// approves it.
package stockchange

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// ID identifies a stock change request.
type ID string

func (id ID) String() string { return string(id) }

// State is where a request stands. Only a pending one can be decided.
type State string

// The states of a request.
const (
	Pending   State = "pending"
	Approved  State = "approved"
	Rejected  State = "rejected"
	Withdrawn State = "withdrawn"
)

// IsValid reports a known state.
func (s State) IsValid() bool {
	switch s {
	case Pending, Approved, Rejected, Withdrawn:
		return true
	}
	return false
}

// MaxReason bounds both the request's reason and the decision's.
const MaxReason = 500

// ErrNotFound is returned for a request the company does not have.
var ErrNotFound = errs.New(errs.KindNotFound, "stock_change", "stock change request not found")

var (
	// ErrApprovalRequired refuses a movement by hand that skips approval.
	ErrApprovalRequired = errs.New(errs.KindConflict, "stock_change", "this stock movement needs a second person: request it for approval")
	// ErrNotSameProduct refuses a re-batch onto another product's batch.
	ErrNotSameProduct = errs.New(errs.KindInvalidInput, "stock_change", "the target batch must be of the same product")
	// ErrInvalid is a request or decision that breaks a rule.
	ErrInvalid = errs.New(errs.KindInvalidInput, "stock_change", "invalid stock change request")
	// ErrNotPending refuses a second decision.
	ErrNotPending = errs.New(errs.KindConflict, "stock_change", "the request is already decided")
	// ErrOwnRequest refuses a requester deciding their own request.
	ErrOwnRequest = errs.New(errs.KindPermissionDenied, "stock_change", "another member must decide your request")
	// ErrNotRequester refuses a withdrawal by anyone else.
	ErrNotRequester = errs.New(errs.KindPermissionDenied, "stock_change", "only the requester can withdraw a request")
)

// Change is one request: stock in, stock out, a write-off, an adjustment, or a re-batch ([TypeRebatch]). Quantity is the
// positive magnitude; Direction is set for an adjustment only, TargetBatchID for a re-batch only.
type Change struct{ s Snapshot }

// TypeRebatch asks to move units to another batch of the same product. It names a request, not a
// movement: approving it writes a rebatch_out and a rebatch_in row.
const TypeRebatch batch.MovementType = "rebatch"

// Snapshot is the stored form of a [Change].
type Snapshot struct {
	ID             ID
	TenantID       tenancy.ID
	BatchID        batch.ID
	Type           batch.MovementType
	Direction      batch.Direction
	Quantity       int64
	Reason         string
	State          State
	RequestedBy    memberid.ID
	RequestedAt    time.Time
	DecidedBy      memberid.ID
	DecidedAt      time.Time
	DecisionReason string
	// MovementID is the ledger row an approval wrote.
	MovementID string
	// TargetBatchID is the right batch of a re-batch.
	TargetBatchID batch.ID
	// ReversesMovementID is the movement a reversal takes back.
	ReversesMovementID string
}

// New asks for stock in or out, a write-off, an adjustment, a re-batch or the reversal of a movement.
func New(s Snapshot, now time.Time) (*Change, error) {
	s.Reason = strings.TrimSpace(s.Reason)
	switch {
	case s.ID == "" || s.TenantID.IsZero() || s.BatchID == "" || s.RequestedBy == "":
		return nil, fmt.Errorf("%w: id, tenant, batch and requester are required", ErrInvalid)
	case !requestable(s.Type):
		return nil, fmt.Errorf("%w: type must be inbound, outbound, write_off, adjustment, rebatch or reversal", ErrInvalid)
	case (s.Type == batch.MovementReversal) != (s.ReversesMovementID != ""):
		return nil, fmt.Errorf("%w: a movement to reverse is required for a reversal, and only for it", ErrInvalid)
	case (s.Type == TypeRebatch) != (s.TargetBatchID != ""):
		return nil, fmt.Errorf("%w: a target batch is required for a rebatch, and only for it", ErrInvalid)
	case s.TargetBatchID == s.BatchID:
		return nil, fmt.Errorf("%w: the target must be another batch", ErrInvalid)
	case s.Quantity <= 0:
		return nil, fmt.Errorf("%w: quantity must be a positive magnitude", ErrInvalid)
	case s.Reason == "" || utf8.RuneCountInString(s.Reason) > MaxReason:
		return nil, fmt.Errorf("%w: a reason of at most %d characters is required", ErrInvalid, MaxReason)
	}
	if err := s.Direction.CheckFor(s.Type); err != nil {
		return nil, err
	}
	s.State, s.RequestedAt = Pending, now.UTC()
	s.DecidedBy, s.DecidedAt, s.DecisionReason, s.MovementID = "", time.Time{}, "", ""
	return &Change{s: s}, nil
}

func requestable(t batch.MovementType) bool {
	switch t {
	case batch.MovementInbound, batch.MovementOutbound, batch.MovementWriteOff, batch.MovementAdjustment, batch.MovementReversal, TypeRebatch:
		return true
	}
	return false
}

// UnmarshalChangeFromDB rebuilds a stored request.
func UnmarshalChangeFromDB(s Snapshot) *Change { return &Change{s: s} }

// Snapshot returns the stored form.
func (c *Change) Snapshot() Snapshot { return c.s }

// ID returns the request id.
func (c *Change) ID() ID { return c.s.ID }

// TenantID returns the owning company.
func (c *Change) TenantID() tenancy.ID { return c.s.TenantID }

// Approve records the decision; movementID names the ledger row the approval writes.
func (c *Change) Approve(by memberid.ID, movementID string, now time.Time) error {
	if err := c.decidable(by); err != nil {
		return err
	}
	c.decide(Approved, by, "", now)
	c.s.MovementID = movementID
	return nil
}

// Reject refuses the request with a reason.
func (c *Change) Reject(by memberid.ID, reason string, now time.Time) error {
	if err := c.decidable(by); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > MaxReason {
		return fmt.Errorf("%w: a reason of at most %d characters is required", ErrInvalid, MaxReason)
	}
	c.decide(Rejected, by, reason, now)
	return nil
}

// Withdraw takes a pending request back; only its requester may.
func (c *Change) Withdraw(by memberid.ID, now time.Time) error {
	if by != c.s.RequestedBy {
		return ErrNotRequester
	}
	if c.s.State != Pending {
		return ErrNotPending
	}
	c.decide(Withdrawn, by, "", now)
	return nil
}

func (c *Change) decidable(by memberid.ID) error {
	if by == "" {
		return fmt.Errorf("%w: decider is required", ErrInvalid)
	}
	if c.s.State != Pending {
		return ErrNotPending
	}
	if by == c.s.RequestedBy {
		return ErrOwnRequest
	}
	return nil
}

func (c *Change) decide(state State, by memberid.ID, reason string, now time.Time) {
	c.s.State, c.s.DecidedBy, c.s.DecidedAt, c.s.DecisionReason = state, by, now.UTC(), reason
}

// Repository persists requests. A request is never deleted.
type Repository interface {
	// Add saves a new request, refusing [stockmovement.ErrAlreadyReversed] for a movement with a pending reversal.
	Add(ctx context.Context, c *Change) error
	// UpdateByID locks the request, runs fn and saves the decision when fn answers true.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Change) (bool, error)) error
}
