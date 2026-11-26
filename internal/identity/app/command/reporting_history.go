package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxReasonChars is the longest reason a manager change may carry: the character limit of the
// history's reason column.
const MaxReasonChars = 500

// checkReason refuses a reason the history column cannot hold, with the field-named code the
// web switches on (reason_too_long, reason_invalid_characters), before anything runs.
func checkReason(field, reason string) error { return textlimit.Chars(field, reason, MaxReasonChars) }

// reportingLog appends to the reporting-line history (ADR 0076 L12). Every command that changes
// a member's manager calls it inside the transaction that makes the change, so the change and its
// row commit or roll back together.
type reportingLog struct {
	history membership.ReportingHistory
}

func newReportingLog(ctor string, h membership.ReportingHistory) reportingLog {
	if h == nil {
		panic("command: " + ctor + " reporting history required")
	}
	return reportingLog{history: h}
}

// change builds the row for one member whose manager moved from prev to next. Platform staff
// (an operator in a foreign company, an impersonation session) are not members of the company:
// the row then carries the operator's person and no member.
func reportingChange(actor authority.Actor, tenantID tenant.ID, id, prev, next membership.ID, reason, batchID string, now time.Time) membership.ReportingChange {
	c := membership.ReportingChange{
		TenantID: tenantID, MembershipID: id, PreviousManagerID: prev, ManagerID: next,
		Reason: reason, BatchID: batchID, ChangedAt: now,
	}
	if actor.ActsAsMemberOf(tenantID) {
		c.ChangedBy = actor.MembershipID()
	} else {
		c.OperatorPersonID = actor.OperatorPersonID()
	}
	return c
}

// record appends one row per change; a no-op change (same manager) has no row.
func (l reportingLog) record(ctx context.Context, changes ...membership.ReportingChange) error {
	if len(changes) == 0 {
		return nil
	}
	if err := l.history.Append(ctx, changes...); err != nil {
		return fmt.Errorf("record reporting history: %w", err)
	}
	return nil
}

// newBatchID is the id the rows of one bulk call share.
func newBatchID() string { return ids.NewV7().String() }
