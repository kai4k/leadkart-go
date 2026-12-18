package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// FollowDoNotContactCommand carries one change of a number's do-not-contact mark: the number, the register's version after the
// change and the state it set.
type FollowDoNotContactCommand struct {
	Mobile  string
	Version int64
	On      bool
}

// FollowDoNotContactHandler makes the leads of a number follow its do-not-contact mark. Each lead is its own aggregate in its
// own transaction (no transaction touches the register or a contact and a lead together), and each applies the change only
// when its version is newer than the last one that lead applied: a late, repeated or out-of-order delivery changes nothing, and
// a stale "on" after a newer "off" never unlists a lead. Turning the mark on unlists a listed lead; turning it off lists nothing.
type FollowDoNotContactHandler struct {
	leads    platformlead.Repository
	byMobile platformlead.MobileFinder
	now      func() time.Time
}

// NewFollowDoNotContactHandler wires the handler.
func NewFollowDoNotContactHandler(leads platformlead.Repository, byMobile platformlead.MobileFinder, now func() time.Time) FollowDoNotContactHandler {
	if now == nil {
		panic("command: NewFollowDoNotContactHandler now required")
	}
	return FollowDoNotContactHandler{leads: leads, byMobile: byMobile, now: now}
}

// Handle applies the change to every lead holding the number; a number with no lead has nothing to follow it.
func (h FollowDoNotContactHandler) Handle(ctx context.Context, cmd FollowDoNotContactCommand) error {
	ids, err := h.byMobile.LeadIDsByMobile(ctx, cmd.Mobile)
	if err != nil {
		return fmt.Errorf("follow do not contact: find the leads: %w", err)
	}
	now := h.now()
	for _, id := range ids {
		err := h.leads.UpdateByID(ctx, id, func(l *platformlead.PlatformLead) (bool, error) {
			return l.FollowDoNotContact(cmd.Version, cmd.On, now)
		})
		if err != nil {
			return fmt.Errorf("follow do not contact: lead %s: %w", id, err)
		}
	}
	return nil
}
