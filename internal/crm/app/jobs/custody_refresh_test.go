package jobs_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// refreshDirectory answers the two point reads the refresh needs.
type refreshDirectory struct {
	current map[string]bool
	manager map[string]string
	err     error
}

func (d refreshDirectory) IsCurrentMember(_ context.Context, _ tenancy.ID, member string) (bool, error) {
	return d.current[member], d.err
}

func (d refreshDirectory) EffectiveManager(_ context.Context, _ tenancy.ID, member string) (string, error) {
	return d.manager[member], d.err
}

// Review G4 final I-4: the custody projection is refreshed the moment a member leaves or returns, so
// the Home reminder read is one indexed read with no fallback walk. The refresh converges on the
// directory's current truth, so a redelivered or reordered event is harmless.
func TestCustodyRefresher_WritesTheMembersCurrentStandIn(t *testing.T) {
	t.Parallel()
	tid := tenant.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	for name, tc := range map[string]struct {
		dir  refreshDirectory
		want string
	}{
		"a leaver's reminders go to their manager":                      {refreshDirectory{current: map[string]bool{}, manager: map[string]string{leaverID: managerID}}, managerID},
		"a returning (or merely inactive) member's stand-in is cleared": {refreshDirectory{current: map[string]bool{leaverID: true}, manager: map[string]string{leaverID: managerID}}, ""},
		"a leaver with nobody above them is clear":                      {refreshDirectory{current: map[string]bool{}, manager: map[string]string{}}, ""},
	} {
		store := &stubCustodyStore{}
		n, err := jobs.NewCustodyRefresher(store, tc.dir).Refresh(t.Context(), tid, leaverID)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n != 1 || len(store.set) != 1 || store.set[0].Assignee != leaverID || store.set[0].Responsible != tc.want {
			t.Errorf("%s: wrote %+v (n=%d), want responsible %q for %s", name, store.set, n, tc.want, leaverID)
		}
	}
}

func TestCustodyRefresher_ADirectoryFailureWritesNothingAndFails(t *testing.T) {
	t.Parallel()
	store := &stubCustodyStore{}
	_, err := jobs.NewCustodyRefresher(store, refreshDirectory{err: errors.New("db down")}).Refresh(t.Context(), "01923400-0000-7000-8000-aaaaaaaa0001", leaverID)
	if err == nil || len(store.set) != 0 {
		t.Fatalf("err %v, writes %+v: want an error (so the event is retried) and no write", err, store.set)
	}
}
