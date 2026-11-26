package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// AuditEventView is one read-side row from common.audit_log_entry
// (migration 20260507000001, ADR 0027). OccurredAt is also the keyset
// sort column. Payload is raw JSONB; HTTP layer surfaces it as-is.
type AuditEventView struct {
	ID            string
	Action        string
	ActorID       string
	TenantID      string
	CorrelationID string
	OccurredAt    time.Time
	DurationMs    int64
	Succeeded     bool
	FailureReason string
	PayloadRaw    []byte
	// BySupport is true when an operator acted under an impersonation session: the
	// stored user is then the OPERATOR, whose person id the tenant must not see.
	BySupport bool
}

// ----- ListAuditEventsByTenant ---------------------------------------------

// ListAuditEventsByTenantQuery returns paginated tenant-scoped audit events.
// Cursor walks (occurred_at_utc DESC, id DESC) per ADR 0038.
// HTTP layer gates: caller must be platform operator or same-tenant admin (ADR 0039).
type ListAuditEventsByTenantQuery struct {
	TenantID tenant.ID
	Cursor   pagination.Cursor
	PageSize int
	// ActorMembershipID keeps what one member of the company did (active or not); From is
	// inclusive and To exclusive. Zero values do not filter (ADR 0076 A3).
	ActorMembershipID membership.ID
	From, To          time.Time
}

// ListAuditEventsByTenantHandler depends on [audit.Reader] only; no
// pgxpool/pgx/sqlc imports per ADR 0047 boundary discipline.
type ListAuditEventsByTenantHandler struct {
	reader audit.Reader
}

// NewListAuditEventsByTenantHandler wires the handler.
func NewListAuditEventsByTenantHandler(reader audit.Reader) ListAuditEventsByTenantHandler {
	if reader == nil {
		panic("query: NewListAuditEventsByTenantHandler reader required")
	}
	return ListAuditEventsByTenantHandler{reader: reader}
}

// Handle returns one page of tenant-scoped events.
func (h ListAuditEventsByTenantHandler) Handle(ctx context.Context, q ListAuditEventsByTenantQuery) (pagination.Page[AuditEventView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[AuditEventView]{}, errors.New("list_audit_by_tenant: tenant id required")
	}
	pageSize := pagination.ClampPageSize(q.PageSize)
	beforeAt, beforeID := cursorOrAuditSentinel(q.Cursor)

	tenantUUID, err := uuid.Parse(q.TenantID.String())
	if err != nil {
		return pagination.Page[AuditEventView]{}, fmt.Errorf("list_audit_by_tenant: parse tenant id: %w", err)
	}

	filter := audit.TenantFilter{From: q.From, To: q.To}
	if !q.ActorMembershipID.IsZero() {
		if filter.ActorMembershipID, err = uuid.Parse(q.ActorMembershipID.String()); err != nil {
			return pagination.Page[AuditEventView]{}, fmt.Errorf("list_audit_by_tenant: parse actor id: %w", err)
		}
	}

	//nolint:gosec // pageSize capped at 200 by ClampPageSize
	entries, err := h.reader.ListByTenant(ctx, tenantUUID, filter, beforeAt, beforeID, int32(pageSize+1))
	if err != nil {
		return pagination.Page[AuditEventView]{}, fmt.Errorf("list_audit_by_tenant: %w", err)
	}

	views := entriesToViews(entries)
	// The tenant sees THAT support acted, never WHICH operator: under an
	// impersonation session the stored user is the operator person id.
	for i := range views {
		if views[i].BySupport {
			views[i].ActorID = ""
		}
	}
	return pagination.BuildPage(views, pageSize, func(v AuditEventView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.OccurredAt, ID: v.ID}
	}), nil
}

// ----- ListAuditEventsByUser -----------------------------------------------

// ListAuditEventsByUserQuery returns paginated person-scoped audit events.
// UserID is the JWT Subject (person_id), not a membership id.
type ListAuditEventsByUserQuery struct {
	UserID   person.ID
	Cursor   pagination.Cursor
	PageSize int
}

// ListAuditEventsByUserHandler depends on [audit.Reader] only.
type ListAuditEventsByUserHandler struct {
	reader audit.Reader
}

// NewListAuditEventsByUserHandler wires the handler.
func NewListAuditEventsByUserHandler(reader audit.Reader) ListAuditEventsByUserHandler {
	if reader == nil {
		panic("query: NewListAuditEventsByUserHandler reader required")
	}
	return ListAuditEventsByUserHandler{reader: reader}
}

// Handle returns one page of person-scoped events.
func (h ListAuditEventsByUserHandler) Handle(ctx context.Context, q ListAuditEventsByUserQuery) (pagination.Page[AuditEventView], error) {
	if q.UserID.IsZero() {
		return pagination.Page[AuditEventView]{}, errors.New("list_audit_by_user: user id required")
	}
	pageSize := pagination.ClampPageSize(q.PageSize)
	beforeAt, beforeID := cursorOrAuditSentinel(q.Cursor)

	userUUID, err := uuid.Parse(q.UserID.String())
	if err != nil {
		return pagination.Page[AuditEventView]{}, fmt.Errorf("list_audit_by_user: parse user id: %w", err)
	}

	//nolint:gosec // pageSize capped at 200 by ClampPageSize
	entries, err := h.reader.ListByUser(ctx, userUUID, beforeAt, beforeID, int32(pageSize+1))
	if err != nil {
		return pagination.Page[AuditEventView]{}, fmt.Errorf("list_audit_by_user: %w", err)
	}

	views := entriesToViews(entries)
	return pagination.BuildPage(views, pageSize, func(v AuditEventView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.OccurredAt, ID: v.ID}
	}), nil
}

// ----- ListPlatformAccess ---------------------------------------------------

// PlatformAccessView is one row of the platform-access trail (ADR 0076 P4): a request a
// platform operator ran in a company that is not theirs, with the reason they gave for entering.
type PlatformAccessView struct {
	ID               string
	Action           string // audit.ActionPlatformScopeRead or ...Write
	OperatorPersonID string
	TenantID         string
	Method           string
	Route            string            // the matched route pattern, never the raw path
	PathIDs          map[string]string // the ids in the path, by wildcard name
	Status           int
	Reason           string
	OccurredAt       time.Time
	DurationMs       int64
}

// ListPlatformAccessQuery filters the trail; every filter is optional.
type ListPlatformAccessQuery struct {
	Filter   audit.AccessFilter
	Cursor   pagination.Cursor
	PageSize int
}

// ListPlatformAccessHandler reads the platform-access trail. The HTTP boundary gates it on
// platform.audit.view (platform-reserved: a Super Admin holds it).
type ListPlatformAccessHandler struct{ reader audit.Reader }

// NewListPlatformAccessHandler wires the handler.
func NewListPlatformAccessHandler(reader audit.Reader) ListPlatformAccessHandler {
	if reader == nil {
		panic("query: NewListPlatformAccessHandler reader required")
	}
	return ListPlatformAccessHandler{reader: reader}
}

// Handle returns one page of platform-access rows.
func (h ListPlatformAccessHandler) Handle(ctx context.Context, q ListPlatformAccessQuery) (pagination.Page[PlatformAccessView], error) {
	pageSize := pagination.ClampPageSize(q.PageSize)
	beforeAt, beforeID := cursorOrAuditSentinel(q.Cursor)
	//nolint:gosec // pageSize capped at 200 by ClampPageSize
	entries, err := h.reader.ListPlatformAccess(ctx, q.Filter, beforeAt, beforeID, int32(pageSize+1))
	if err != nil {
		return pagination.Page[PlatformAccessView]{}, fmt.Errorf("list_platform_access: %w", err)
	}
	views := make([]PlatformAccessView, 0, len(entries))
	for _, e := range entries {
		v := PlatformAccessView{
			ID: uuidStringOrEmpty(e.ID), Action: e.Action, OperatorPersonID: uuidStringOrEmpty(e.UserID),
			TenantID: uuidStringOrEmpty(e.TenantID), OccurredAt: e.OccurredAtUTC, DurationMs: e.Duration.Milliseconds(),
		}
		// The payload is what the scope middleware wrote; a row that does not parse still lists.
		var p struct {
			Method  string            `json:"method"`
			Route   string            `json:"route"`
			PathIDs map[string]string `json:"path_ids"`
			Status  int               `json:"status"`
			Reason  string            `json:"reason"`
		}
		if json.Unmarshal(e.Payload, &p) == nil {
			v.Method, v.Route, v.PathIDs, v.Status, v.Reason = p.Method, p.Route, p.PathIDs, p.Status, p.Reason
		}
		views = append(views, v)
	}
	return pagination.BuildPage(views, pageSize, func(v PlatformAccessView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.OccurredAt, ID: v.ID}
	}), nil
}

// ----- helpers --------------------------------------------------------------

// cursorOrAuditSentinel decodes the keyset cursor to (occurred_at, id),
// falling back to the audit package's first-page sentinel when empty or malformed.
func cursorOrAuditSentinel(c pagination.Cursor) (time.Time, uuid.UUID) {
	if c.ID == "" && c.SortValue.IsZero() {
		return pagination.FirstPageSortValue(), uuid.Max
	}
	id, err := uuid.Parse(c.ID)
	if err != nil {
		// Malformed cursor ID — fall back to sentinel (belt-and-braces;
		// HTTP boundary should already reject invalid cursors).
		return pagination.FirstPageSortValue(), uuid.Max
	}
	return c.SortValue, id
}

func entriesToViews(entries []audit.Entry) []AuditEventView {
	out := make([]AuditEventView, 0, len(entries))
	for _, e := range entries {
		v := AuditEventView{
			ID:            uuidStringOrEmpty(e.ID),
			Action:        e.Action,
			ActorID:       uuidStringOrEmpty(e.UserID),
			TenantID:      uuidStringOrEmpty(e.TenantID),
			CorrelationID: uuidStringOrEmpty(e.CorrelationID),
			OccurredAt:    e.OccurredAtUTC,
			DurationMs:    e.Duration.Milliseconds(),
			Succeeded:     e.Succeeded,
			FailureReason: e.FailureReason,
			PayloadRaw:    e.Payload,
			BySupport:     e.ActOperatorID != uuid.Nil,
		}
		out = append(out, v)
	}
	return out
}

func uuidStringOrEmpty(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}
