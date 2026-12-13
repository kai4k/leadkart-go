// platform_access_audit.go — the durable trail of what LeadKart staff do inside a company
// (ADR 0076 P3-P5). The operator scope (X-Tenant-Id) is the one door into a company that is not the
// operator's own; every request through it that the auth gate accepted leaves one row in
// common.audit_log_entry, written once the handler returned and before the response is flushed
// (bounded by authn.AuditWriteTimeout), naming the operator, the company, the route pattern, the ids
// in the path, the answer and the reason given at entry.
package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// strictAuditWriter writes one audit row and returns the database error ([audit.Writer.WriteStrict]),
// because this trail owns its failure policy: log at ERROR and count, never fail the request.
type strictAuditWriter interface {
	WriteStrict(ctx context.Context, e audit.Entry) error
}

// newScopeAccessRecorder returns the [authn.ScopeAccessRecorder] the API installs on TenantScope.
// A failed write increments leadkart.platform.access_audit_write_failed (alert on it) and is logged
// at ERROR; the request it describes has already been answered.
func newScopeAccessRecorder(w strictAuditWriter, log *slog.Logger, meter metric.Meter) authn.ScopeAccessRecorder {
	failures, err := meter.Int64Counter("leadkart.platform.access_audit_write_failed",
		metric.WithDescription("Platform-access audit rows that could not be written (ADR 0076 P4); alert on any"))
	if err != nil {
		log.Error("platform access audit: cannot create the failure counter", "err", err)
	}
	return func(ctx context.Context, a authn.ScopeAccess) {
		entry, err := scopeAccessEntry(a)
		if err == nil {
			err = w.WriteStrict(ctx, entry)
		}
		if err == nil {
			return
		}
		log.ErrorContext(ctx, "platform access audit: row not written",
			"operator_person_id", a.OperatorPersonID, "tenant_id", a.TenantID, "route", a.Route, "err", err)
		if failures != nil {
			failures.Add(ctx, 1)
		}
	}
}

func scopeAccessEntry(a authn.ScopeAccess) (audit.Entry, error) {
	operator, err := uuid.Parse(a.OperatorPersonID)
	if err != nil {
		return audit.Entry{}, err
	}
	tenantID, err := uuid.Parse(a.TenantID)
	if err != nil {
		return audit.Entry{}, err
	}
	payload, err := json.Marshal(struct {
		Method  string            `json:"method"`
		Route   string            `json:"route"`
		PathIDs map[string]string `json:"path_ids,omitzero"`
		Status  int               `json:"status"`
		Reason  string            `json:"reason"`
	}{a.Method, a.Route, a.PathIDs, a.Status, a.Reason})
	if err != nil {
		return audit.Entry{}, err
	}
	action := audit.ActionPlatformScopeWrite
	if a.Method == http.MethodGet || a.Method == http.MethodHead {
		action = audit.ActionPlatformScopeRead
	}
	return audit.Entry{
		Action: action, UserID: operator, TenantID: tenantID, Duration: a.Duration, Succeeded: a.Status < http.StatusBadRequest,
		Payload: payload, ActOperatorID: operator, ActReason: a.Door, // the door it entered by (review AUD N-4)
	}, nil
}
