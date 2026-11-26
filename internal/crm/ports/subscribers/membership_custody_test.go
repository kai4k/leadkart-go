package subscribers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

type custodyStoreSpy struct{ wrote []string }

func (*custodyStoreSpy) PendingHolders(context.Context) ([]jobs.PendingHolder, error) {
	return nil, nil
}

func (s *custodyStoreSpy) SetResponsible(_ context.Context, _ tenant.ID, assignee, responsible string) (int, error) {
	s.wrote = append(s.wrote, assignee+"->"+responsible)
	return 1, nil
}

type custodyDirectory struct{ active bool }

func (d custodyDirectory) IsActiveMember(context.Context, tenancy.ID, string) (bool, error) {
	return d.active, nil
}

func (custodyDirectory) EffectiveManager(context.Context, tenancy.ID, string) (string, error) {
	return "01923400-0000-7000-8000-aaaaaaaa00a2", nil
}

// Review G4 final I-4: a member leaving or returning refreshes their reminders' stand-in at once.
func TestMembershipCustodySubscriber_RefreshesOnLeavingAndReturning(t *testing.T) {
	t.Parallel()
	member, tid := uuid.MustParse("01923400-0000-7000-8000-aaaaaaaa00a1"), uuid.MustParse("01923400-0000-7000-8000-aaaaaaaa0001")
	for name, tc := range map[string]struct {
		active bool
		fire   func(*subscribers.MembershipCustodySubscriber) error
		want   string
	}{
		"deactivated": {false, func(s *subscribers.MembershipCustodySubscriber) error {
			return s.HandleDeactivated(t.Context(), &identityevents.MembershipDeactivatedV1{MembershipID: member, TenantIDClaim: tid})
		}, member.String() + "->01923400-0000-7000-8000-aaaaaaaa00a2"},
		"reactivated": {true, func(s *subscribers.MembershipCustodySubscriber) error {
			return s.HandleReactivated(t.Context(), &identityevents.MembershipReactivatedV1{MembershipID: member, TenantIDClaim: tid})
		}, member.String() + "->"},
	} {
		store := &custodyStoreSpy{}
		sub := subscribers.NewMembershipCustodySubscriber(jobs.NewCustodyRefresher(store, custodyDirectory{active: tc.active}), silentLog())
		if err := tc.fire(sub); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(store.wrote) != 1 || store.wrote[0] != tc.want {
			t.Errorf("%s: wrote %v, want [%s]", name, store.wrote, tc.want)
		}
	}
}
