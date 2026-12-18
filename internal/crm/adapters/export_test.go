package adapters

import (
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// FollowUpSeeks is how many statements a follow-ups read runs for the filter (one per unit), for the test that holds the seeks of a lead
// search to the matched leads up to MaxLeadSeeks and to one beyond.
func FollowUpSeeks(f reminder.FollowUpFilter) int { return len(followUpUnits(f)) }

// FollowUpWalk is one walk of a follow-ups read as the reader plans it, and whether the walk judges a residual.
type FollowUpWalk struct {
	Walk, Member, Lead string
	Residual           bool
}

// FollowUpWalks is the walks the reader makes for the filter and whether each judges a residual, for the table test of walkPlans and hasResidual.
func FollowUpWalks(f reminder.FollowUpFilter) []FollowUpWalk {
	plans, a := planFollowUp(uuid.Nil, f, 51, false, pagination.Cursor{})
	var out []FollowUpWalk
	for _, p := range plans {
		w := FollowUpWalk{Walk: p.walk, Residual: a.hasResidual(p)}
		if p.member.Valid {
			w.Member = uuid.UUID(p.member.Bytes).String()
		}
		if p.lead.Valid {
			w.Lead = uuid.UUID(p.lead.Bytes).String()
		}
		out = append(out, w)
	}
	return out
}

// FilterUnits is how many reads a lead list filter splits into (one per owner and per city or stage), for the test that a city asked twice
// in other spellings is read once.
func FilterUnits(f crmlead.ListFilter) []crmlead.ListFilter { return filterUnits(f) }

// LeadSegmentStarts is, for each sort that walks more than one segment, the cursor the reader issues when its budget ends before a segment begins, one per
// segment in the sort's order and in both directions, for the test that every one of them opens.
func LeadSegmentStarts() map[string][]pagination.Cursor {
	out := map[string][]pagination.Cursor{}
	for sort, ls := range leadSorts {
		if len(ls.segments) < 2 {
			continue
		}
		for _, desc := range []bool{false, true} {
			for _, s := range ls.segments {
				out[sort] = append(out[sort], segmentStart(s, desc))
			}
		}
	}
	return out
}

// LeadWalkerKeys is the statement names of the dispatch table (lead_walk_table_pg.go) and LeadSegmentStatements what each sort's segments name, for the test
// that the two agree and that no entry is filed under another statement's name.
func LeadWalkerKeys() []string {
	out := make([]string, 0, len(leadWalkers))
	for k := range leadWalkers {
		out = append(out, k)
	}
	return out
}

// LeadSegmentStatement is one segment of a sort: the statement it runs and whether it is the null segment.
type LeadSegmentStatement struct {
	Sort, Statement string
	Nulls           bool
}

func LeadSegmentStatements() []LeadSegmentStatement {
	var out []LeadSegmentStatement
	for sort, ls := range leadSorts {
		for _, s := range ls.segments {
			out = append(out, LeadSegmentStatement{Sort: sort, Statement: s.statement, Nulls: s.nulls})
		}
	}
	return out
}
