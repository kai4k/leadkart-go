package savedview_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
)

func TestView_VisibleTo(t *testing.T) {
	t.Parallel()
	shared := params()
	shared.Visibility = "team"
	for name, c := range map[string]struct {
		p        savedview.NewParams
		member   memberid.ID
		managers []memberid.ID
		archived bool
		want     bool
	}{
		"own private":          {p: params(), member: "m1", want: true},
		"manager's private":    {p: params(), member: "m2", managers: []memberid.ID{"m1"}},
		"manager's team":       {p: shared, member: "m2", managers: []memberid.ID{"m3", "m1"}, want: true},
		"peer's team":          {p: shared, member: "m2", managers: []memberid.ID{"m3"}},
		"archived":             {p: params(), member: "m1", archived: true},
		"no membership at all": {p: shared},
	} {
		v, err := savedview.New(c.p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c.archived {
			v.Archive(now)
		}
		if got := v.VisibleTo(c.member, c.managers); got != c.want {
			t.Errorf("%s: visible %v, want %v", name, got, c.want)
		}
	}
}
