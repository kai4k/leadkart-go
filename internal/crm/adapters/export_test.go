package adapters

import "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"

// FollowUpSeeks is how many statements a follow-ups read runs for the filter (one per unit), for the test that holds the seeks of a lead
// search to the matched leads up to MaxLeadSeeks and to one beyond.
func FollowUpSeeks(f reminder.FollowUpFilter) int { return len(followUpUnits(f)) }
