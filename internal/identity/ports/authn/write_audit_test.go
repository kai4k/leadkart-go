// arch-test:raw-sql-reason — not SQL: the string is a hostile error body an upstream
// sent as a problem code, asserting the audit keeps no code it cannot trust.

package authn_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

type writeLog struct {
	mu   sync.Mutex
	rows []authn.WriteRecord
}

func (l *writeLog) record(_ context.Context, w authn.WriteRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = append(l.rows, w)
}

const (
	auditThing   = "0190a000-0000-7000-8000-0000000000c1"
	auditMember  = "0190a000-0000-7000-8000-0000000000d1"
	auditCommand = "0190a000-0000-7000-8000-0000000000e1"
)

// auditTree is the API's shape in small: TenantScope around the write audit around a mux whose write
// routes sit behind the auth gate (one public route has none).
func auditTree(claims *jwt.Claims, status int, rows *writeLog, scope *accessLog) http.Handler {
	v := &fakeVerifier{claims: claims}
	if claims != nil {
		v.claims = withFreshness(claims)
	}
	gate := authn.RequireFreshStamp(v, alwaysFresh{})
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"thing_refused","secret":"s3cr3t-response"}`))
	})
	mux := http.NewServeMux()
	mux.Handle("PATCH /api/v1/things/{thingId}", gate(ok))
	mux.Handle("GET /api/v1/things/{thingId}", gate(ok))
	mux.Handle("POST /api/v1/things", authn.TenantScopeWritable(gate(ok)))
	mux.Handle("POST /api/v1/auth/login", ok)
	mux.Handle("POST /api/v1/boom", gate(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })))
	mux.Handle("PATCH /api/v1/permissions/{thingId}", authn.RequirePermission(v, alwaysFresh{}, "platform.tenants.view")(ok))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return authn.TenantScope(fakeTenants{tenantB: true}.Lookup, log, authn.WithScopeAccessRecorder(scope.record, time.Now))(
		authn.AuditWrites(rows.record, time.Now)(mux))
}

func auditReq(t *testing.T, method, path string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(`{"password":"hunter2-request"}`))
	r.Header.Set("Authorization", "Bearer tok")
	return r
}

func memberClaims() *jwt.Claims {
	c := &jwt.Claims{TenantID: tenantA, TenantSlug: "acme", MembershipID: auditMember, IsPlatform: false}
	c.Subject = "0190a000-0000-7000-8000-0000000000f2"
	return c
}

func serveAudit(t *testing.T, h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func onlyRow(t *testing.T, l *writeLog) authn.WriteRecord {
	t.Helper()
	if len(l.rows) != 1 {
		t.Fatalf("recorded %d write rows, want exactly 1: %+v", len(l.rows), l.rows)
	}
	return l.rows[0]
}

// Every write that reaches a route leaves exactly one record, once the handler returned: the method, the
// route pattern (never the raw path), the ids in the path, the status, the X-Command-Id, and who acted
// in which company. A success carries no code.
func TestAuditWrites_RecordsASuccessfulWrite(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	r := auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing)
	r.Header.Set("X-Command-Id", auditCommand)
	serveAudit(t, auditTree(memberClaims(), http.StatusOK, &rows, &scope), r)

	got := onlyRow(t, &rows)
	want := authn.WriteRecord{
		Method: http.MethodPatch, Route: "PATCH /api/v1/things/{thingId}", PathIDs: map[string]string{"thingId": auditThing},
		Status: http.StatusOK, CommandID: auditCommand,
		PersonID: memberClaims().Subject, MembershipID: auditMember, TenantID: tenantA,
	}
	got.Duration = 0
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("record =\n %+v\nwant\n %+v", got, want)
	}
	if len(scope.rows) != 0 {
		t.Errorf("an in-company write left %d scope rows, want none", len(scope.rows))
	}
}

// A refusal is recorded like a success, with the problem's machine code and the caller the gate verified.
func TestAuditWrites_RecordsARefusalWithItsCode(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	rec := serveAudit(t, auditTree(memberClaims(), http.StatusOK, &rows, &scope), auditReq(t, http.MethodPatch, "/api/v1/permissions/"+auditThing))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want the gate's 403", rec.Code)
	}
	got := onlyRow(t, &rows)
	if got.Status != http.StatusForbidden || got.Code != "forbidden" || got.PersonID != memberClaims().Subject || got.TenantID != tenantA {
		t.Fatalf("record = %+v, want 403 forbidden by the member", got)
	}

	rows = writeLog{}
	serveAudit(t, auditTree(memberClaims(), http.StatusConflict, &rows, &scope), auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing))
	if got := onlyRow(t, &rows); got.Status != http.StatusConflict || got.Code != "thing_refused" {
		t.Fatalf("handler refusal = %+v, want 409 thing_refused", got)
	}

	// a body that is not a problem leaves no code; a code that is not a machine code is not kept
	rows = writeLog{}
	odd := http.NewServeMux()
	odd.Handle("POST /api/v1/odd", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"Not A Code; DROP TABLE"}`))
	}))
	serveAudit(t, authn.AuditWrites(rows.record, time.Now)(odd), auditReq(t, http.MethodPost, "/api/v1/odd"))
	if got := onlyRow(t, &rows); got.Code != "" || got.Status != http.StatusBadRequest {
		t.Fatalf("odd refusal = %+v, want 400 and no code", got)
	}
}

// A write that needs no session (sign-in) and a write whose token does not verify are recorded with no
// person and no company.
func TestAuditWrites_RecordsAnonymousWrites(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	serveAudit(t, auditTree(memberClaims(), http.StatusUnauthorized, &rows, &scope), auditReq(t, http.MethodPost, "/api/v1/auth/login"))
	got := onlyRow(t, &rows)
	if got.PersonID != "" || got.TenantID != "" || got.MembershipID != "" || got.Route != "POST /api/v1/auth/login" || got.Status != http.StatusUnauthorized {
		t.Fatalf("sign-in record = %+v, want an anonymous 401 on the route", got)
	}

	rows = writeLog{}
	bad := http.NewServeMux()
	bad.Handle("PATCH /api/v1/things/{thingId}", authn.RequireFreshStamp(&fakeVerifier{err: io.EOF}, alwaysFresh{})(http.NotFoundHandler()))
	serveAudit(t, authn.AuditWrites(rows.record, time.Now)(bad), auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing))
	if got := onlyRow(t, &rows); got.PersonID != "" || got.Code != "unauthenticated" || got.Status != http.StatusUnauthorized {
		t.Fatalf("bad token record = %+v, want an anonymous 401 unauthenticated", got)
	}
}

// An impersonation session's write names the operator and the session (the act chain), and no member:
// the session's membership id is synthetic.
func TestAuditWrites_RecordsTheImpersonationChain(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	c := memberClaims()
	c.Act = &jwt.ActClaim{Reason: "ticket 77"}
	serveAudit(t, auditTree(c, http.StatusOK, &rows, &scope), auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing))
	got := onlyRow(t, &rows)
	if got.ActOperatorID != c.Subject || got.ActSessionID == "" || got.ActReason != "ticket 77" || got.MembershipID != "" || got.TenantID != tenantA {
		t.Fatalf("impersonated record = %+v, want the operator, the session and the reason, and no member", got)
	}
}

// The Super Admin is flagged, and so is a LeadKart staff token.
func TestAuditWrites_FlagsTheSuperUserAndThePlatform(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	c := reasonOperator()
	c.IsSuperUser = true
	serveAudit(t, auditTree(c, http.StatusOK, &rows, &scope), auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing))
	if got := onlyRow(t, &rows); !got.IsSuperUser || !got.IsPlatform || got.PersonID != c.Subject {
		t.Fatalf("super user record = %+v, want both flags", got)
	}
}

// Neither the request body nor the response body (passwords, tokens, PII) reaches the record; only the
// problem's code is read from a refusal.
func TestAuditWrites_KeepsNoBody(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusConflict} {
		var rows writeLog
		var scope accessLog
		serveAudit(t, auditTree(memberClaims(), status, &rows, &scope), auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing))
		dump := fmt.Sprintf("%+v", onlyRow(t, &rows))
		for _, secret := range []string{"hunter2", "password", "s3cr3t", "secret"} {
			if strings.Contains(dump, secret) {
				t.Errorf("status %d: the record holds %q: %s", status, secret, dump)
			}
		}
	}
}

// Reads are not write records, nor are requests no route matched; a malformed X-Command-Id is not kept.
func TestAuditWrites_SkipsReadsAndUnroutedRequests(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	h := auditTree(memberClaims(), http.StatusOK, &rows, &scope)
	serveAudit(t, h, auditReq(t, http.MethodGet, "/api/v1/things/"+auditThing))
	serveAudit(t, h, auditReq(t, http.MethodPost, "/api/v1/nowhere"))
	if len(rows.rows) != 0 {
		t.Fatalf("recorded %+v, want nothing for a read and an unrouted write", rows.rows)
	}
	r := auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing)
	r.Header.Set("X-Command-Id", "not-a-uuid\x00")
	serveAudit(t, h, r)
	if got := onlyRow(t, &rows); got.CommandID != "" {
		t.Fatalf("command id = %q, want none for a malformed header", got.CommandID)
	}
}

// A handler that panics still leaves its record (500) and the panic carries on to the recover layer.
func TestAuditWrites_RecordsAPanic(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	h := auditTree(memberClaims(), http.StatusOK, &rows, &scope)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		serveAudit(t, h, auditReq(t, http.MethodPost, "/api/v1/boom"))
	}()
	if got := onlyRow(t, &rows); got.Status != http.StatusInternalServerError || got.Route != "POST /api/v1/boom" {
		t.Fatalf("panic record = %+v, want 500 on the route", got)
	}
}

// ADR 0087 (amends ADR 0076 P4): an operator's write into a foreign company is ONE row, the write
// record, carrying the company, the operator and the reason; the scope trail keeps the reads.
func TestAuditWrites_AForeignScopeWriteIsOneRecordWithTheReason(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	h := auditTree(reasonOperator(), http.StatusCreated, &rows, &scope)
	r := auditReq(t, http.MethodPost, "/api/v1/things")
	r.Header.Set(authn.TenantScopeHeader, tenantB)
	r.Header.Set(authn.TenantScopeReasonHeader, "support ticket 4412")
	serveAudit(t, h, r)
	got := onlyRow(t, &rows)
	if !got.Scoped || got.ScopeReason != "support ticket 4412" || got.TenantID != tenantB || got.PersonID != reasonOperator().Subject ||
		got.ActOperatorID != reasonOperator().Subject || got.ActReason != authn.ScopeActReason || got.MembershipID != "" {
		t.Fatalf("scoped write record = %+v, want the foreign company, the operator and the reason", got)
	}
	if len(scope.rows) != 0 {
		t.Fatalf("the scope trail recorded the write too: %+v", scope.rows)
	}

	rows = writeLog{}
	read := auditReq(t, http.MethodGet, "/api/v1/things/"+auditThing)
	read.Header.Set(authn.TenantScopeHeader, tenantB)
	read.Header.Set(authn.TenantScopeReasonHeader, "support ticket 4412")
	serveAudit(t, h, read)
	if len(rows.rows) != 0 || len(scope.rows) != 1 {
		t.Fatalf("a scoped read left %d write rows and %d scope rows, want 0 and 1", len(rows.rows), len(scope.rows))
	}
}

func TestAuditWrites_PanicsWithoutRecorderOrClock(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func(){
		"recorder": func() { authn.AuditWrites(nil, time.Now) },
		"clock":    func() { authn.AuditWrites(func(context.Context, authn.WriteRecord) {}, nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("no %s: no panic", name)
				}
			}()
			build()
		}()
	}
}
