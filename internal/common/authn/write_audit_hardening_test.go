package authn_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// Review AUD I-1: each recorder runs under a deadline of [authn.AuditWriteTimeout], so a stalled audit
// table cannot hold a write's answer past it; the request's own cancellation does not reach it.
func TestAuditWrites_RecordersRunUnderTheAuditDeadline(t *testing.T) {
	t.Parallel()
	var writeDeadline, scopeDeadline time.Time
	var writeCanceled bool
	writes := func(ctx context.Context, _ authn.WriteRecord) {
		writeDeadline, _ = ctx.Deadline()
		writeCanceled = ctx.Err() != nil
	}
	scope := func(ctx context.Context, _ authn.ScopeAccess) { scopeDeadline, _ = ctx.Deadline() }
	mux := http.NewServeMux()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	gate := authn.RequireFreshStamp(&fakeVerifier{claims: withFreshness(reasonOperator())}, alwaysFresh{})
	mux.Handle("POST /api/v1/things", authn.TenantScopeWritable(gate(ok)))
	mux.Handle("GET /api/v1/things/{thingId}", gate(ok))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := authn.TenantScope(fakeTenants{tenantB: true}.Lookup, log, authn.WithScopeAccessRecorder(scope, time.Now))(authn.AuditWrites(writes, time.Now)(mux))

	ctx, cancel := context.WithCancel(t.Context())
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/things", http.NoBody)
	r.Header.Set("Authorization", "Bearer tok")
	cancel()             // the client went away; the record must still be written
	before := time.Now() // arch-test:wall-clock — the deadline is set on the real clock
	h.ServeHTTP(httptest.NewRecorder(), r)
	after := time.Now() // arch-test:wall-clock — the deadline is set on the real clock, between before and after
	if writeDeadline.Before(before.Add(authn.AuditWriteTimeout)) || writeDeadline.After(after.Add(authn.AuditWriteTimeout)) || writeCanceled {
		t.Fatalf("write recorder deadline %v (canceled %v), want within %v of the request and not canceled", writeDeadline, writeCanceled, authn.AuditWriteTimeout)
	}

	read := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/things/"+auditThing, http.NoBody)
	read.Header.Set("Authorization", "Bearer tok")
	read.Header.Set(authn.TenantScopeHeader, tenantB)
	read.Header.Set(authn.TenantScopeReasonHeader, "support ticket 9")
	h.ServeHTTP(httptest.NewRecorder(), read)
	if scopeDeadline.IsZero() || time.Until(scopeDeadline) > authn.AuditWriteTimeout {
		t.Fatalf("scope recorder deadline %v, want within %v", scopeDeadline, authn.AuditWriteTimeout)
	}
}

// Review AUD M-4: a path value is recorded as its canonical UUID; anything else (a phone number, a
// megabyte of text) as a short bounded placeholder, never the raw value.
func TestAuditWrites_PathValuesAreValidatedAndBounded(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		strings.ToUpper(auditThing):             auditThing,
		"+919876543210":                         "invalid:_9198765",
		strings.Repeat("x", 10_000):             "invalid:xxxxxxxx",
		"a\x00b":                                "invalid:a_b",
		"ok-key_1":                              "invalid:ok-key_1",
		"{" + strings.ToUpper(auditThing) + "}": auditThing,
	} {
		var rows writeLog
		mux := http.NewServeMux()
		mux.Handle("PATCH /api/v1/things/{thingId}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/v1/things/x", http.NoBody)
		r.SetPathValue("thingId", raw) // as the mux would: a test sets it after routing below
		h := authn.AuditWrites(rows.record, time.Now)(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req.Pattern = "PATCH /api/v1/things/{thingId}"
			req.SetPathValue("thingId", raw)
			w.WriteHeader(http.StatusOK)
		}))
		h.ServeHTTP(httptest.NewRecorder(), r)
		if got := onlyRow(t, &rows).PathIDs["thingId"]; got != want {
			t.Errorf("path value %.20q recorded as %q, want %q", raw, got, want)
		}
	}
}

// Review AUD M-5: a refusal larger than the kept head (a 422 with many field errors) keeps its code:
// the problem's "error" member is read from the head of the body.
func TestAuditWrites_KeepsTheCodeOfALargeRefusal(t *testing.T) {
	t.Parallel()
	var rows writeLog
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/big", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":"validation_failed","title":"x","errors":{`))
		for i := range 2000 {
			_, _ = w.Write([]byte(`"field_` + strings.Repeat("y", i%7) + `":["invalid"],`))
		}
		_, _ = w.Write([]byte(`"last":["invalid"]}}`))
	}))
	serveAudit(t, authn.AuditWrites(rows.record, time.Now)(mux), auditReq(t, http.MethodPost, "/api/v1/big"))
	if got := onlyRow(t, &rows); got.Code != "validation_failed" || got.Status != http.StatusUnprocessableEntity {
		t.Fatalf("large refusal = %+v, want 422 validation_failed", got)
	}

	// a code that comes after a member too long for the head is not guessed
	rows = writeLog{}
	late := http.NewServeMux()
	late.Handle("POST /api/v1/late", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"detail":"` + strings.Repeat("z", 10_000) + `","error":"late_code"}`))
	}))
	serveAudit(t, authn.AuditWrites(rows.record, time.Now)(late), auditReq(t, http.MethodPost, "/api/v1/late"))
	if got := onlyRow(t, &rows); got.Code != "" {
		t.Fatalf("late code = %q, want none", got.Code)
	}
}

// Review AUD M-1: a company lifecycle write through the path door (suspend, activate: a platform route
// that keeps the operator's own tenant bound) names the company entered, the operator's own membership
// as such, never as a membership of that company, and the path door's act reason.
func TestAuditWrites_APathLifecycleWritePairsTheCompanyWithTheOperator(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	op := reasonOperator()
	op.MembershipID = auditMember
	op.Permissions = append(op.Permissions, "identity.tenants.suspend")
	v := &fakeVerifier{claims: withFreshness(op)}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/tenants/{tenantId}/suspend", authn.TenantScopeLifecycle("tenantId")(
		authn.RequirePlatformGate(v, alwaysFresh{})("identity.tenants.suspend")(
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := authn.TenantScope(fakeTenants{tenantB: true}.Lookup, log, authn.WithScopeAccessRecorder(scope.record, time.Now))(authn.AuditWrites(rows.record, time.Now)(mux))
	r := auditReq(t, http.MethodPost, "/api/v1/tenants/"+tenantB+"/suspend")
	r.Header.Set(authn.TenantScopeReasonHeader, "fraud report 12")
	rec := serveAudit(t, h, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("suspend: %d %s", rec.Code, rec.Body.String())
	}
	got := onlyRow(t, &rows)
	if !got.Scoped || got.TenantID != tenantB || got.MembershipID != "" || got.OperatorMembershipID != auditMember ||
		got.ActOperatorID != op.Subject || got.ActReason != authn.ScopeActReasonPath || got.ScopeReason != "fraud report 12" {
		t.Fatalf("lifecycle record = %+v, want company B, no member of it, the operator's membership and the path door", got)
	}
}

// Review AUD M-9: an X-Command-Id is kept only in its canonical 36-character form.
func TestAuditWrites_KeepsOnlyACanonicalCommandID(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		auditCommand:                              auditCommand,
		strings.ToUpper(auditCommand):             auditCommand,
		"urn:uuid:" + auditCommand:                "",
		"{" + auditCommand + "}":                  "",
		strings.ReplaceAll(auditCommand, "-", ""): "",
	} {
		var rows writeLog
		var scope accessLog
		r := auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing)
		r.Header.Set("X-Command-Id", raw)
		serveAudit(t, auditTree(memberClaims(), http.StatusOK, &rows, &scope), r)
		if got := onlyRow(t, &rows).CommandID; got != want {
			t.Errorf("X-Command-Id %q kept as %q, want %q", raw, got, want)
		}
	}
}

// Review AUD C-1: a handler names the ids it vetted (an impersonation session, its company) on its
// write record through the typed hook; a value that is not an id is not kept.
func TestAuditWrites_AHandlerNamesItsVettedTargets(t *testing.T) {
	t.Parallel()
	var rows writeLog
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/sessions", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authn.NoteWriteTarget(r.Context(), authn.WriteTargetSession, strings.ToUpper(auditThing))
		authn.NoteWriteTarget(r.Context(), authn.WriteTargetTenant, tenantB)
		authn.NoteWriteTarget(r.Context(), authn.WriteTargetTenant+"x", tenantB)
		authn.NoteWriteTarget(r.Context(), authn.WriteTargetSession, "not an id")
		w.WriteHeader(http.StatusCreated)
	}))
	serveAudit(t, authn.AuditWrites(rows.record, time.Now)(mux), auditReq(t, http.MethodPost, "/api/v1/sessions"))
	got := onlyRow(t, &rows)
	if len(got.Targets) != 2 || got.Targets["session_id"] != auditThing || got.Targets["target_tenant_id"] != tenantB {
		t.Fatalf("targets = %+v, want the session and the company only", got.Targets)
	}
	// outside a write the hook is a no-op
	authn.NoteWriteTarget(t.Context(), authn.WriteTargetSession, auditThing)
}

// Review AUD M-3: a Super Admin inside an impersonation session (whose token is downgraded) is still
// flagged, from the act claim.
func TestAuditWrites_FlagsAnImpersonatingSuperUser(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var scope accessLog
	c := memberClaims()
	c.Act = &tokenclaims.ActClaim{Sub: "0190a000-0000-7000-8000-0000000000a9", SessionID: auditThing, Reason: "ticket 77", SuperUser: true}
	serveAudit(t, auditTree(c, http.StatusOK, &rows, &scope), auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing))
	if got := onlyRow(t, &rows); !got.IsSuperUser || got.IsPlatform || got.ActOperatorID != c.Act.Sub {
		t.Fatalf("impersonating super user = %+v, want is_super_user from the act claim", got)
	}
}
