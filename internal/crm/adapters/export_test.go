package adapters

import (
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// FollowUpSeeks is how many statements a follow-ups read runs for the filter (one per unit), for the test that holds the seeks of a lead
// search to the matched leads up to MaxLeadSeeks and to one beyond.
func FollowUpSeeks(f reminder.FollowUpFilter) int { return len(followUpUnits(f)) }

// FilterUnits is how many reads a lead list filter splits into (one per owner and per city or stage), for the test that a city asked twice
// in other spellings is read once.
func FilterUnits(f crmlead.ListFilter) []crmlead.ListFilter { return filterUnits(f) }
