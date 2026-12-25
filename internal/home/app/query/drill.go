package query

import "time"

// Drill is the list a number opens: the app, that list's own query parameters and, for members,
// the page state (a member id is never a filter: it must not reach a URL).
type Drill struct {
	App       string              `json:"app"`
	Filters   map[string][]string `json:"filters,omitzero"`
	PageState *PageState          `json:"page_state,omitzero"`
}

// PageState is what the web keeps out of the URL.
type PageState struct {
	Members []string `json:"members"`
}

// openStages are the lead stages still being worked.
var openStages = []string{"new", "contacted", "interested", "negotiation"}

// drill builds a Drill from name, value pairs; a name given twice carries both values.
func drill(app string, pairs ...string) Drill {
	d := Drill{App: app}
	for i := 0; i+1 < len(pairs); i += 2 {
		if d.Filters == nil {
			d.Filters = map[string][]string{}
		}
		d.Filters[pairs[i]] = append(d.Filters[pairs[i]], pairs[i+1])
	}
	return d
}

func openLeads(pairs ...string) Drill {
	for _, s := range openStages {
		pairs = append(pairs, "stage", s)
	}
	return drill("leads", pairs...)
}

func (d Drill) of(member string) Drill {
	d.PageState = &PageState{Members: []string{member}}
	return d
}

func civil(t time.Time) string { return t.Format(time.DateOnly) }
