package ports

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// An `assignee` or `team` outside the caller's scope is never refused: the filter is cut with what the caller already
// sees (ADR 0076 section 2.3, tasks they assigned included), so it may return rows or an empty page, never more.
func TestListWorkItems_FiltersOutsideTheScopeOnlyNarrow(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	w := newScopeWorld(t)
	h := handleListWorkItems(silent(), w.app)

	for name, tc := range map[string]struct {
		query string
		perms []string
		want  []string
	}{
		"own: an outsider shows only what I assigned them": {"assignee=" + w.outsider, nil, []string{w.assignedByMe.String()}},
		"team: the same":                        {"assignee=" + w.outsider, []string{p.ReadTeam}, []string{w.assignedByMe.String()}},
		"own: an outsider's team is the same":   {"team=" + w.outsider, nil, []string{w.assignedByMe.String()}},
		"own: a report's tasks are not mine":    {"assignee=" + w.report, nil, []string{}},
		"own: my team is not my scope":          {"team=" + w.self + "&assignee=" + w.report, nil, []string{w.mine.String(), w.leavers[0].String(), w.leavers[1].String()}},
		"all: an outsider shows all their work": {"assignee=" + w.outsider, []string{p.ReadAll}, []string{w.outside.String(), w.assignedByMe.String()}},
	} {
		rec := w.call(t, h, http.MethodGet, "/?"+tc.query, "", tc.perms...)
		var got ListWorkItemsResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Errorf("%s: %d %s, want 200", name, rec.Code, rec.Body.String())
			continue
		}
		ids := []string{}
		for _, it := range got.Items {
			ids = append(ids, it.ID)
		}
		slices.Sort(ids)
		slices.Sort(tc.want)
		if !slices.Equal(ids, tc.want) {
			t.Errorf("%s: %v, want %v", name, ids, tc.want)
		}
	}
}
