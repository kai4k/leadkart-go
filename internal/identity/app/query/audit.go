package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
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
	// ActorMembershipID and ActorName say which member of the company did it (C4-2): empty for a
	// system event, for a support row (the operator stays unnamed) and without a [WithActors] directory.
	ActorMembershipID string
	ActorName         string
}

// ----- who did it (C4-2) ----------------------------------------------------

// ActorRef is a person as an audit feed names them. MembershipID is empty when the lookup is by person
// alone (the platform trail) or the person has no membership in the company asked about.
type ActorRef struct {
	PersonID     person.ID
	MembershipID membership.ID
	Name         string
}

// ActorDirectory is the consumer-side port that names the people behind audit rows, one batched read
// per page. Any status resolves: a member who has left keeps their name (ADR 0076 L3).
type ActorDirectory interface {
	// InTenant returns the members of ONE company among the people asked (membership id and name).
	InTenant(ctx context.Context, tenantID tenant.ID, people []person.ID) ([]ActorRef, error)
	// Persons returns the names of people, whatever company they belong to (LeadKart staff names
	// on the platform trail; the caller's own on their own feed).
	Persons(ctx context.Context, people []person.ID) ([]ActorRef, error)
}

// AuditOption configures a read handler that names what its rows point at (people, companies).
type AuditOption func(*auditWiring)

// auditWiring is what the options set; a nil directory leaves the rows carrying ids only.
type auditWiring struct {
	actors    ActorDirectory
	companies CompanyNamer
}

func wireAudit(opts []AuditOption) auditWiring {
	var w auditWiring
	for _, o := range opts {
		o(&w)
	}
	return w
}

// WithActors makes a handler name the people behind its rows.
func WithActors(d ActorDirectory) AuditOption { return func(w *auditWiring) { w.actors = d } }

func auditActors(opts []AuditOption) ActorDirectory { return wireAudit(opts).actors }

// distinctPeople returns each non-nil id once, in first-seen order.
func distinctPeople(ids iter.Seq[uuid.UUID]) []person.ID {
	seen := map[uuid.UUID]struct{}{}
	var out []person.ID
	for id := range ids {
		if _, dup := seen[id]; dup || id == uuid.Nil {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, person.ID(id.String()))
	}
	return out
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
	// Modules and RecordIDs keep the rows of those modules and records ([audit.TenantFilter]).
	Modules   []string
	RecordIDs []uuid.UUID
}

// AuditFeedSort is the company feed's only order, newest first; its cursor is bound to it.
const AuditFeedSort = "created:desc"

// ListAuditEventsByTenantHandler depends on [audit.Reader] only; no
// pgxpool/pgx/sqlc imports per ADR 0047 boundary discipline.
type ListAuditEventsByTenantHandler struct {
	reader audit.Reader
	actors ActorDirectory // nil: rows carry the person id only
}

// NewListAuditEventsByTenantHandler wires the handler.
func NewListAuditEventsByTenantHandler(reader audit.Reader, opts ...AuditOption) ListAuditEventsByTenantHandler {
	if reader == nil {
		panic("query: NewListAuditEventsByTenantHandler reader required")
	}
	return ListAuditEventsByTenantHandler{reader: reader, actors: auditActors(opts)}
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

	filter := audit.TenantFilter{From: q.From, To: q.To, Modules: q.Modules, RecordIDs: q.RecordIDs}
	if !q.ActorMembershipID.IsZero() {
		if filter.ActorMembershipID, err = uuid.Parse(q.ActorMembershipID.String()); err != nil {
			return pagination.Page[AuditEventView]{}, fmt.Errorf("list_audit_by_tenant: parse actor id: %w", err)
		}
	}

	//nolint:gosec // pageSize capped at 200 by ClampPageSize
	entries, stop, err := h.reader.ListByTenant(ctx, tenantUUID, filter, beforeAt, beforeID, int32(pageSize+1))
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
	var resume *pagination.Cursor
	if stop != nil {
		resume = &pagination.Cursor{Key: AuditFeedSort, SortValue: stop.At, ID: stop.ID.String()}
	}
	page, err := pagination.BuildWalkPage(views, pageSize, resume, pagination.BindTenant(pagination.ListIdentityAuditEvents, q.TenantID), func(v AuditEventView) pagination.Cursor {
		return pagination.Cursor{Key: AuditFeedSort, SortValue: v.OccurredAt, ID: v.ID}
	})
	if err != nil {
		return pagination.Page[AuditEventView]{}, err
	}
	if err := h.nameActors(ctx, q.TenantID, page.Items); err != nil {
		return pagination.Page[AuditEventView]{}, fmt.Errorf("list_audit_by_tenant: %w", err)
	}
	return page, nil
}

// nameActors fills the member id and name of each row's actor with one lookup for the page. A
// support row has no ActorID by now, so the operator is neither asked about nor named.
func (h ListAuditEventsByTenantHandler) nameActors(ctx context.Context, tenantID tenant.ID, items []AuditEventView) error {
	if h.actors == nil || len(items) == 0 {
		return nil
	}
	people := distinctPeople(func(yield func(uuid.UUID) bool) {
		for _, v := range items {
			if id, err := uuid.Parse(v.ActorID); err == nil && !yield(id) {
				return
			}
		}
	})
	if len(people) == 0 {
		return nil
	}
	refs, err := h.actors.InTenant(ctx, tenantID, people)
	if err != nil {
		return fmt.Errorf("name actors: %w", err)
	}
	byPerson := make(map[string]ActorRef, len(refs))
	for _, r := range refs {
		byPerson[r.PersonID.String()] = r
	}
	for i := range items {
		if r, ok := byPerson[items[i].ActorID]; ok {
			items[i].ActorMembershipID, items[i].ActorName = r.MembershipID.String(), r.Name
		}
	}
	return nil
}

// ----- ListAuditEventsByUser -----------------------------------------------

// ListAuditEventsByUserQuery returns paginated person-scoped audit events.
// UserID is the JWT Subject (person_id), not a membership id.
type ListAuditEventsByUserQuery struct {
	UserID   person.ID
	Cursor   pagination.Cursor
	PageSize int
	// CallerTenantID and CallerMembershipID are the caller's membership in the company they are
	// signed in to: the actor of each row is the caller, so that membership id names them on this
	// company's rows (their memberships elsewhere are not read here).
	CallerTenantID     tenant.ID
	CallerMembershipID membership.ID
}

// ListAuditEventsByUserHandler depends on [audit.Reader] (and, to name the caller, an [ActorDirectory]).
type ListAuditEventsByUserHandler struct {
	reader audit.Reader
	actors ActorDirectory // nil: rows carry the person id only
}

// NewListAuditEventsByUserHandler wires the handler.
func NewListAuditEventsByUserHandler(reader audit.Reader, opts ...AuditOption) ListAuditEventsByUserHandler {
	if reader == nil {
		panic("query: NewListAuditEventsByUserHandler reader required")
	}
	return ListAuditEventsByUserHandler{reader: reader, actors: auditActors(opts)}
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
	page, err := pagination.BuildPage(views, pageSize, pagination.BindPerson(pagination.ListIdentityMyAuditEvents, q.UserID), func(v AuditEventView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.OccurredAt, ID: v.ID}
	})
	if err != nil {
		return pagination.Page[AuditEventView]{}, err
	}
	if err := h.nameCaller(ctx, q, page.Items); err != nil {
		return pagination.Page[AuditEventView]{}, fmt.Errorf("list_audit_by_user: %w", err)
	}
	return page, nil
}

// nameCaller names the caller on their own rows: one read of their name for the page, and their
// membership id on the rows of the company they are in.
func (h ListAuditEventsByUserHandler) nameCaller(ctx context.Context, q ListAuditEventsByUserQuery, items []AuditEventView) error {
	if h.actors == nil || len(items) == 0 {
		return nil
	}
	refs, err := h.actors.Persons(ctx, []person.ID{q.UserID})
	if err != nil {
		return fmt.Errorf("name caller: %w", err)
	}
	if len(refs) == 0 {
		return nil
	}
	for i := range items {
		items[i].ActorName = refs[0].Name
		if !q.CallerTenantID.IsZero() && items[i].TenantID == q.CallerTenantID.String() {
			items[i].ActorMembershipID = q.CallerMembershipID.String()
		}
	}
	return nil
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
	// OperatorName is the staff member's display name (C4-2); empty when none is on file.
	OperatorName string
	// TenantDisplayName is the company's display name (RW3-1); empty when the company is unknown.
	TenantDisplayName string
}

// ListPlatformAccessQuery filters the trail; every filter is optional.
type ListPlatformAccessQuery struct {
	Filter   audit.AccessFilter
	Cursor   pagination.Cursor
	PageSize int
}

// ListPlatformAccessHandler reads the platform-access trail. The HTTP boundary gates it on
// platform.audit.view (platform-reserved: a Super Admin holds it).
type ListPlatformAccessHandler struct {
	reader    audit.Reader
	actors    ActorDirectory // nil: rows carry the person id only
	companies CompanyNamer   // nil: rows carry the company id only
}

// NewListPlatformAccessHandler wires the handler.
func NewListPlatformAccessHandler(reader audit.Reader, opts ...AuditOption) ListPlatformAccessHandler {
	if reader == nil {
		panic("query: NewListPlatformAccessHandler reader required")
	}
	w := wireAudit(opts)
	return ListPlatformAccessHandler{reader: reader, actors: w.actors, companies: w.companies}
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
	page, err := pagination.BuildPage(views, pageSize, pagination.BindPlatform(pagination.ListIdentityPlatformAccess), func(v PlatformAccessView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.OccurredAt, ID: v.ID}
	})
	if err != nil {
		return pagination.Page[PlatformAccessView]{}, err
	}
	if err := h.nameOperators(ctx, page.Items); err != nil {
		return pagination.Page[PlatformAccessView]{}, fmt.Errorf("list_platform_access: %w", err)
	}
	if err := h.nameCompanies(ctx, page.Items); err != nil {
		return pagination.Page[PlatformAccessView]{}, fmt.Errorf("list_platform_access: %w", err)
	}
	return page, nil
}

// nameCompanies fills the company name of each row with one lookup for the page (RW3-1).
func (h ListPlatformAccessHandler) nameCompanies(ctx context.Context, items []PlatformAccessView) error {
	ids := make([]tenant.ID, 0, len(items))
	for _, v := range items {
		ids = append(ids, tenant.ID(v.TenantID))
	}
	named, err := companiesByID(ctx, h.companies, ids)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].TenantDisplayName = named[tenant.ID(items[i].TenantID)].DisplayName
	}
	return nil
}

// nameOperators fills the staff name of each row with one lookup for the page.
func (h ListPlatformAccessHandler) nameOperators(ctx context.Context, items []PlatformAccessView) error {
	if h.actors == nil || len(items) == 0 {
		return nil
	}
	people := distinctPeople(func(yield func(uuid.UUID) bool) {
		for _, v := range items {
			if id, err := uuid.Parse(v.OperatorPersonID); err == nil && !yield(id) {
				return
			}
		}
	})
	if len(people) == 0 {
		return nil
	}
	refs, err := h.actors.Persons(ctx, people)
	if err != nil {
		return fmt.Errorf("name operators: %w", err)
	}
	byPerson := make(map[string]string, len(refs))
	for _, r := range refs {
		byPerson[r.PersonID.String()] = r.Name
	}
	for i := range items {
		items[i].OperatorName = byPerson[items[i].OperatorPersonID]
	}
	return nil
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
