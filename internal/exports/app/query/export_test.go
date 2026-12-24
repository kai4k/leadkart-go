package query_test

import (
	"cmp"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/exports/app/query"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest/exportrequesttest"
)

const route = "POST /api/v1/things/export"

func clock() time.Time { return time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC) }

type object struct{ err error }

func (o object) Get(context.Context, string) (io.ReadCloser, int64, error) {
	if o.err != nil {
		return nil, 0, o.err
	}
	return io.NopCloser(strings.NewReader("a,b")), 3, nil
}

// ready is a repository holding member's finished export "id".
func ready(t *testing.T, claims string) *exportrequesttest.FakeRepository {
	t.Helper()
	spec := exportrequest.Spec{Route: route, Name: "things", Format: "csv"}
	r, err := exportrequest.New("id", "company", "member", spec, []byte(claims), clock())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	repo := exportrequesttest.NewFakeRepository()
	if _, err := repo.Add(t.Context(), r); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := repo.UpdateByID(t.Context(), "company", "id", func(r *exportrequest.ExportRequest) error {
		return r.MarkReady("things.csv", "key", 1, clock())
	}); err != nil {
		t.Fatalf("MarkReady: %v", err)
	}
	return repo
}

func TestGetExportHandler_ShowsOnlyTheRequester(t *testing.T) {
	t.Parallel()
	h := query.NewGetExportHandler(ready(t, `{}`))
	v, err := h.Handle(t.Context(), query.GetExportQuery{TenantID: "company", ID: "id", MembershipID: "member"})
	if err != nil || v.Status != "ready" || v.FileName != "things.csv" || v.ExpiresAt.IsZero() {
		t.Fatalf("view = %+v, %v", v, err)
	}
	if _, err := h.Handle(t.Context(), query.GetExportQuery{TenantID: "company", ID: "id", MembershipID: "other"}); !errors.Is(err, exportrequest.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestOpenExportFileHandler_RefusesWhatItCannotVouchFor(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		permissions map[string][]string
		can         bool
		store       object
		want        error
		ifHeld      map[string][]string
		claims      string
	}{
		"held":           {permissions: map[string][]string{route: {"p"}}, can: true},
		"revoked":        {permissions: map[string][]string{route: {"p"}}, want: query.ErrForbidden},
		"unknown export": {can: true, want: exportrequest.ErrNotFound},
		"object is gone": {permissions: map[string][]string{route: {"p"}}, can: true, store: object{objectstore.ErrObjectNotFound}, want: exportrequest.ErrExpired},
		"built wider than now held": {permissions: map[string][]string{route: nil}, ifHeld: map[string][]string{route: {"purchase.bills.read"}},
			claims: `{"tenant_id":"0198c000-0000-7000-8000-000000000001","permission":["purchase.bills.read"]}`, want: query.ErrForbidden},
		"never held the wider": {permissions: map[string][]string{route: nil}, ifHeld: map[string][]string{route: {"purchase.bills.read"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := query.NewOpenExportFileHandler(ready(t, cmp.Or(c.claims, `{}`)), c.store, c.permissions, c.ifHeld, clock)
			file, err := h.Handle(t.Context(), query.OpenExportFileQuery{
				GetExportQuery: query.GetExportQuery{TenantID: "company", ID: "id", MembershipID: "member"},
				Can:            func(string) bool { return c.can },
			})
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if err == nil {
				_ = file.Body.Close()
			}
		})
	}
}
