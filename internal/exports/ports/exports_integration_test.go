//go:build integration

// arch-test:no-timeout-needed — every call runs under t.Context against a local database.
// arch-test:no-synctest — real HTTP and database.
package ports_test

import (
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

const (
	openRoute  = "POST /api/v1/open/export"
	gatedRoute = "POST /api/v1/gated/export"
	fileRoute  = "GET /api/v1/exports/{id}/file"
)

// far is a ready time whose file is still served whenever the test runs.
var far = time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)

type rig struct {
	f     hosttest.HTTPFixture
	store *hosttest.MemoryObjects
	repo  *exportsadapters.ExportRequestRepository
	owner hosttest.RegisteredTenant
}

func newRig(t *testing.T) rig {
	t.Helper()
	f, store := hosttest.NewExportsFixture(t, []exportsapp.Builder{
		{Name: "open", Route: openRoute},
		{Name: "gated", Route: gatedRoute, Permissions: []string{"nobody.holds.this"}},
	})
	return rig{
		f: f, store: store, repo: exportsadapters.NewExportRequestRepository(hosttest.DepsOf(f.Pool, time.Now).Tx),
		owner: f.RegisterAndLogin(t, "exports"),
	}
}

func (r rig) ask(t *testing.T, route, query string) (exportrequest.ID, error) {
	t.Helper()
	e, err := exportrequest.New(exportrequest.ID(uuid.NewString()), tenancy.ID(r.owner.TenantID), r.owner.MembershipID,
		exportrequest.Spec{Route: route, Name: "things", Format: "csv", Query: query}, []byte(`{}`), far)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r.repo.Add(t.Context(), e)
}

func (r rig) pending(t *testing.T, route string) exportrequest.ID {
	t.Helper()
	id, err := r.ask(t, route, uuid.NewString())
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	return id
}

func (r rig) finish(t *testing.T, id exportrequest.ID, fn func(*exportrequest.ExportRequest) error) {
	t.Helper()
	if err := r.repo.UpdateByID(t.Context(), tenancy.ID(r.owner.TenantID), id, fn); err != nil {
		t.Fatalf("UpdateByID: %v", err)
	}
}

// ready stores a file and finishes a request for it at readyAt.
func (r rig) ready(t *testing.T, route string, readyAt time.Time) exportrequest.ID {
	t.Helper()
	id := r.pending(t, route)
	if err := r.store.Put(t.Context(), id.String(), []byte("a,b\n1,2\n"), "text/csv"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	r.finish(t, id, func(e *exportrequest.ExportRequest) error { return e.MarkReady("things.csv", id.String(), 1, readyAt) })
	return id
}

func (r rig) get(t *testing.T, path, token string) hosttest.HttpResp {
	t.Helper()
	return r.f.AuthedJSON(t, http.MethodGet, "/api/v1/exports/"+path, token, nil)
}

func TestRequestExport_SameAskWhilePendingReturnsTheSameID(t *testing.T) {
	t.Parallel()
	r := newRig(t)

	first, err := r.ask(t, openRoute, "a=1")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if again, err := r.ask(t, openRoute, "a=1"); err != nil || again != first {
		t.Fatalf("again = %q, %v, want %q", again, err, first)
	}
}

func TestRequestExport_EleventhPendingIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for i := range exportrequest.MaxPending {
		if _, err := r.ask(t, openRoute, strconv.Itoa(i)); err != nil {
			t.Fatalf("ask %d: %v", i, err)
		}
	}

	if _, err := r.ask(t, openRoute, "one too many"); !errors.Is(err, exportrequest.ErrPendingLimit) {
		t.Fatalf("err = %v, want ErrPendingLimit", err)
	}
}

func TestGetExport_AnotherMemberOrCompanyGets404(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.ready(t, openRoute, far).String()
	_, member := r.f.CreateMemberAndLogin(t, r.owner, "exp")
	other := r.f.RegisterAndLogin(t, "otherco")

	r.f.WantStatus(t, "requester", r.get(t, id, r.owner.AccessToken), http.StatusOK)
	for who, token := range map[string]string{"member": member, "company": other.AccessToken} {
		for _, path := range []string{id, id + "/file"} {
			if got := r.get(t, path, token); got.Status != http.StatusNotFound {
				t.Errorf("%s GET %s = %d, want 404", who, path, got.Status)
			}
		}
	}
}

func TestExportFile_UnfinishedOrFailedOffersNoFile(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	pending := r.pending(t, openRoute)
	failed := r.pending(t, openRoute)
	r.finish(t, failed, func(e *exportrequest.ExportRequest) error { return e.MarkFailed(far) })

	for _, id := range []exportrequest.ID{pending, failed} {
		if got := r.get(t, id.String()+"/file", r.owner.AccessToken); got.Status != http.StatusConflict {
			t.Errorf("file = %d, want 409", got.Status)
		}
	}
}

func TestExportFile_ExpiredIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.ready(t, openRoute, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))

	if got := r.get(t, id.String()+"/file", r.owner.AccessToken); got.Status != http.StatusGone {
		t.Fatalf("file = %d, want 410", got.Status)
	}
}

func TestExportFile_ARevokedPermissionRefusesTheDownload(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.ready(t, gatedRoute, far)

	if got := r.get(t, id.String()+"/file", r.owner.AccessToken); got.Status != http.StatusForbidden {
		t.Fatalf("file = %d, want 403", got.Status)
	}
}

func TestExportFile_LeavesOneExportRow(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.ready(t, openRoute, far)

	got := r.get(t, id.String()+"/file", r.owner.AccessToken)

	r.f.WantStatus(t, "file", got, http.StatusOK)
	if string(got.Body) != "a,b\n1,2\n" || got.Header.Get("Content-Disposition") == "" {
		t.Fatalf("download = %q %v", got.Body, got.Header)
	}
	rows := hosttest.WriteAuditRows(t, r.f.Pool, fileRoute, "", "")
	if len(rows) != 1 || rows[0].Action != audit.ActionAPIExport || !rows[0].Succeeded {
		t.Fatalf("audit rows = %+v, want one api.export", rows)
	}
}
