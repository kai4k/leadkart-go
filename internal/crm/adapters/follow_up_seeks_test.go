package adapters_test

import (
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// AC3b fix wave 3 (N4): a follow-ups search that found leads is one seek per lead up to adapters.MaxLeadSeeks of them, each on the lead's own
// range of the lead index; above that it is one seek over all the leads (lead_id = ANY, a Sort bounded by those leads' own reminders). The
// owners named and the member's "mine" are never multiplied by the leads: they are residuals of that one seek (and the scope is checked by
// primary key on the page, as it always is).
func TestFollowUpSeeks_ALeadSearchIsOneSeekPerLeadOnlyUpToTheCap(t *testing.T) {
	t.Parallel()
	leads := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = uuid.NewString()
		}
		return out
	}
	owners := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	member := uuid.NewString()
	for _, tc := range []struct {
		name string
		f    reminder.FollowUpFilter
		want int
	}{
		{"20 leads, no owner", reminder.FollowUpFilter{LeadIDs: leads(20)}, 20},
		{"21 leads, no owner", reminder.FollowUpFilter{LeadIDs: leads(21)}, 1},
		{"500 leads, no owner", reminder.FollowUpFilter{LeadIDs: leads(500)}, 1},
		{"20 leads of three owners", reminder.FollowUpFilter{LeadIDs: leads(20), Owners: owners}, 60},
		{"21 leads of three owners", reminder.FollowUpFilter{LeadIDs: leads(21), Owners: owners}, 1},
		{"500 leads of three owners", reminder.FollowUpFilter{LeadIDs: leads(500), Owners: owners}, 1},
		{"500 leads, mine", reminder.FollowUpFilter{LeadIDs: leads(500), Mine: member}, 1},
		{"500 leads, a scope of 50 members and the pool", reminder.FollowUpFilter{LeadIDs: leads(500), LeadScope: append(leads(50), crmlead.UnassignedPool)}, 1},
		{"500 leads, a scope of nobody", reminder.FollowUpFilter{LeadIDs: leads(500), LeadScope: []string{}}, 0},
		{"no leads, three owners", reminder.FollowUpFilter{Owners: owners}, 3},
	} {
		if got := adapters.FollowUpSeeks(tc.f); got != tc.want {
			t.Errorf("%s: %d seeks, want %d (cap %s)", tc.name, got, tc.want, strconv.Itoa(adapters.MaxLeadSeeks))
		}
	}
}
