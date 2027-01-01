package savedview_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
)

const (
	member = "0190a000-0000-7000-8000-0000000000a1"
	phone  = "9876543210"
)

var (
	now   = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	lists = savedview.Lists{"identity.permission_requests": {PageKeys: []string{"requester"}}, "notifications.inbox": {}}
)

func payload() savedview.Payload {
	return savedview.Payload{Version: 1, Layout: "list", JSON: []byte(`{}`)}
}

func params() savedview.NewParams {
	return savedview.NewParams{
		ID: "v1", TenantID: "t1", Owner: "m1", Lists: lists, ListKey: "identity.permission_requests",
		Name: "  Mine  ", Visibility: "private", Payload: payload(), Now: now,
	}
}

func TestSavedView_LimitsAndDefault(t *testing.T) {
	t.Parallel()

	v, err := savedview.New(params())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if v.Name() != "Mine" || v.IsArchived() {
		t.Fatalf("name %q archived %v", v.Name(), v.IsArchived())
	}

	full := params()
	full.LiveCount = savedview.MaxLivePerList
	if _, err := savedview.New(full); !errors.Is(err, savedview.ErrTooManyViews) {
		t.Fatalf("51st view: %v", err)
	}
	full.LiveCount--
	if _, err := savedview.New(full); err != nil {
		t.Fatalf("50th view: %v", err)
	}

	big := params()
	big.Payload.JSON = []byte(strings.Repeat("a", savedview.MaxPayloadBytes+1))
	if _, err := savedview.New(big); !errors.Is(err, savedview.ErrPayloadTooLarge) {
		t.Fatalf("big payload: %v", err)
	}

	for name, tc := range map[string]struct {
		edit func(*savedview.NewParams)
		want error
	}{
		"unknown list":   {func(p *savedview.NewParams) { p.ListKey = "crm.nothing" }, savedview.ErrUnknownList},
		"blank name":     {func(p *savedview.NewParams) { p.Name = "  " }, savedview.ErrInvalidName},
		"long name":      {func(p *savedview.NewParams) { p.Name = strings.Repeat("a", 61) }, savedview.ErrInvalidName},
		"bad visibility": {func(p *savedview.NewParams) { p.Visibility = "public" }, savedview.ErrInvalidVisibility},
		"not decoded":    {func(p *savedview.NewParams) { p.Payload = savedview.Payload{} }, savedview.ErrInvalidPayload},
		"wrong version":  {func(p *savedview.NewParams) { p.Payload.Version = 2 }, savedview.ErrInvalidPayload},
		"wrong layout":   {func(p *savedview.NewParams) { p.Payload.Layout = "grid" }, savedview.ErrInvalidPayload},
		"bad sort":       {func(p *savedview.NewParams) { p.Payload.Sort = "x" }, savedview.ErrInvalidPayload},
		"undeclared key": {func(p *savedview.NewParams) { p.Payload.Page = map[string][]string{"phone": {member}} }, savedview.ErrInvalidPayload},
		"not an id":      {func(p *savedview.NewParams) { p.Payload.Page = map[string][]string{"requester": {phone}} }, savedview.ErrInvalidPayload},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := params()
			tc.edit(&p)
			if _, err := savedview.New(p); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}

	if changed := v.Share(now); !changed || v.Visibility() != savedview.Team {
		t.Fatal("share")
	}
	if v.Share(now) {
		t.Fatal("sharing a shared view is a no-op")
	}
	if !v.Unshare(now) || v.Visibility() != savedview.Private {
		t.Fatal("unshare")
	}
	if !v.Archive(now) || v.Archive(now) {
		t.Fatal("archive once")
	}
	if _, err := v.Rename("Other", now); !errors.Is(err, savedview.ErrNotFound) {
		t.Fatalf("an archived view takes no change: %v", err)
	}

	d := savedview.NewDefault("t1", memberid.ID("m1"), "identity.permission_requests", now)
	if !d.Choose("v1", now) || d.Choose("v1", now) || d.ViewID() != "v1" {
		t.Fatal("choose")
	}
	if !d.Clear(now) || d.Clear(now) || d.ViewID() != "" {
		t.Fatal("clear")
	}
}

func TestSavedViews_WebOnlyListKeysAreAccepted(t *testing.T) {
	t.Parallel()
	p := params()
	p.ListKey = "notifications.inbox"
	if _, err := savedview.New(p); err != nil {
		t.Fatalf("web-only list: %v", err)
	}
}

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

func TestSavedView_AlertsOnlyOnAnAlertableList(t *testing.T) {
	t.Parallel()
	alertable := savedview.Lists{"platform.marketplace_leads": {Alertable: true}, "notifications.inbox": {}}

	p := params()
	p.Lists, p.ListKey, p.Alerts = alertable, "notifications.inbox", true
	if _, err := savedview.New(p); !errors.Is(err, savedview.ErrNotAlertable) {
		t.Fatalf("new on a plain list: %v", err)
	}
	p.ListKey = "platform.marketplace_leads"
	v, err := savedview.New(p)
	if err != nil || !v.Alerts() {
		t.Fatalf("new: alerts %v, err %v", v != nil && v.Alerts(), err)
	}
	if changed, err := v.ChangeAlerts(alertable, false, now); err != nil || !changed || v.Alerts() {
		t.Fatalf("off: changed %v alerts %v err %v", changed, v.Alerts(), err)
	}
	if changed, err := v.ChangeAlerts(alertable, false, now); err != nil || changed {
		t.Fatalf("off twice: changed %v err %v", changed, err)
	}

	plain := params()
	plain.Lists, plain.ListKey = alertable, "notifications.inbox"
	w, err := savedview.New(plain)
	if err != nil {
		t.Fatalf("plain: %v", err)
	}
	if _, err := w.ChangeAlerts(alertable, true, now); !errors.Is(err, savedview.ErrNotAlertable) {
		t.Fatalf("turning on for a plain list: %v", err)
	}
}
