package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// ErrInboxRowNotFound — no row of the company with that id that the caller may see (404): another
// company's row and a row of a kind the caller may not import read the same.
var ErrInboxRowNotFound = errors.New("imports: inbox row not found")

// InboxRows is the read side of the Import inbox the queries need (the pg repository implements it).
type InboxRows interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id inbox.ID) (*inbox.Row, error)
	ListWaitingOn(ctx context.Context, tenantID tenant.ID, parent inbox.Ref, kinds []string, limit int) ([]*inbox.Row, error)
	CountWaitingOn(ctx context.Context, tenantID tenant.ID, parent inbox.Ref, kinds []string) (int, error)
	ListByFilter(ctx context.Context, tenantID tenant.ID, f inbox.Filter, after pagination.Cursor, limit int) ([]*inbox.Row, error)
}

// InboxRowView is one row of the Import inbox as a reader sees it: the row as it was held or last
// edited, why it is to fix and the parent it waits for, how it was resolved or dismissed, and (on the
// row's own read) the rows waiting for it of the kinds the caller may import.
type InboxRowView struct {
	ID              string
	ImportID        string
	Kind            string
	SourceKey       string
	Status          inbox.Status
	Payload         json.RawMessage
	Reasons         []bulkimport.Reason
	WaitingFor      *bulkimport.Ref
	WaitingChildren []ChildView
	// WaitingChildrenTotal counts every child of the kinds the caller may import; WaitingChildren names
	// the oldest [MaxWaitingChildren] of them.
	WaitingChildrenTotal int
	RecordID             string
	ResolvedState        string
	DismissReason        string
	// EditedByMembershipID or EditedByOperatorPersonID names the last editor (ADR 0087), with EditedAt;
	// a row never edited has none.
	EditedByMembershipID     string
	EditedByOperatorPersonID string
	EditedAt                 time.Time
	CreatedAt                time.Time
	UpdatedAt                time.Time
	Version                  int64
}

// MaxWaitingChildren is the most children a row's read names (final review M5): a supplier with
// hundreds of waiting products answers the oldest of them, and their total.
const MaxWaitingChildren = 100

// ChildView is a row that waits, or waited, for another: its id, kind, key and where it stands.
type ChildView struct {
	ID        string
	Kind      string
	SourceKey string
	Status    inbox.Status
}

// GetInboxRowQuery asks for one row of the company's inbox. May reports whether the caller may import
// a kind: a row of any other kind is not theirs to see.
type GetInboxRowQuery struct {
	TenantID tenant.ID
	ID       inbox.ID
	May      func(bulkimport.Kind) bool
}

// GetInboxRowHandler answers one inbox row with the rows waiting for it (every status, of the kinds
// the caller may import).
type GetInboxRowHandler struct {
	rows InboxRows
}

// NewGetInboxRowHandler wires the handler.
func NewGetInboxRowHandler(rows InboxRows) GetInboxRowHandler {
	if rows == nil {
		panic("imports query: NewGetInboxRowHandler rows required")
	}
	return GetInboxRowHandler{rows: rows}
}

// Handle answers the row or [ErrInboxRowNotFound].
func (h GetInboxRowHandler) Handle(ctx context.Context, q GetInboxRowQuery) (InboxRowView, error) {
	r, err := h.rows.GetByID(ctx, q.TenantID, q.ID)
	if errors.Is(err, inbox.ErrNotFound) {
		return InboxRowView{}, ErrInboxRowNotFound
	}
	if err != nil {
		return InboxRowView{}, fmt.Errorf("get inbox row: %w", err)
	}
	if kind, ok := bulkimport.ParseKind(r.Kind()); !ok || q.May == nil || !q.May(kind) {
		return InboxRowView{}, ErrInboxRowNotFound
	}
	v := inboxRowView(r)
	v.WaitingChildren = []ChildView{}
	if r.SourceKey() == "" {
		return v, nil // a row held without a key is no row's parent
	}
	var kinds []string // another kind's row is not the caller's to see (its own read is 404)
	for _, k := range bulkimport.Kinds() {
		if k.LandsPerRow() && q.May(k) {
			kinds = append(kinds, string(k))
		}
	}
	parent := inbox.Ref{Kind: r.Kind(), SourceKey: r.SourceKey()}
	children, err := h.rows.ListWaitingOn(ctx, q.TenantID, parent, kinds, MaxWaitingChildren)
	if err != nil {
		return InboxRowView{}, fmt.Errorf("get inbox row: children: %w", err)
	}
	v.WaitingChildrenTotal = len(children)
	if len(children) == MaxWaitingChildren {
		if v.WaitingChildrenTotal, err = h.rows.CountWaitingOn(ctx, q.TenantID, parent, kinds); err != nil {
			return InboxRowView{}, fmt.Errorf("get inbox row: count children: %w", err)
		}
	}
	for _, c := range children {
		v.WaitingChildren = append(v.WaitingChildren, ChildView{ID: c.ID().String(), Kind: c.Kind(), SourceKey: c.SourceKey(), Status: c.Status()})
	}
	return v, nil
}

// inboxRowView is the row as a reader sees it, without its children.
func inboxRowView(r *inbox.Row) InboxRowView {
	return InboxRowView{
		ID: r.ID().String(), ImportID: r.ImportID(), Kind: r.Kind(), SourceKey: r.SourceKey(), Status: r.Status(),
		Payload: r.Payload(), Reasons: contractReasons(r.Reasons()), WaitingFor: contractRef(r.WaitingFor()),
		RecordID: r.RecordID(), ResolvedState: string(r.ResolvedState()), DismissReason: r.DismissReason(),
		EditedByMembershipID: r.EditedBy().MembershipID.String(), EditedByOperatorPersonID: r.EditedBy().OperatorPersonID.String(),
		EditedAt:  r.EditedAt(),
		CreatedAt: r.CreatedAt(), UpdatedAt: r.UpdatedAt(), Version: int64(r.Version()),
	}
}

// contractReasons is the inbox's reasons in the contract's words (bulkimport.Reason: the wire shape).
func contractReasons(rs []inbox.Reason) []bulkimport.Reason {
	out := make([]bulkimport.Reason, len(rs))
	for i, r := range rs {
		out[i] = bulkimport.Reason{Code: r.Code, Field: r.Field, Ref: contractRef(r.Ref), RecordID: r.RecordID}
	}
	return out
}

func contractRef(ref *inbox.Ref) *bulkimport.Ref {
	if ref == nil {
		return nil
	}
	return &bulkimport.Ref{Kind: bulkimport.Kind(ref.Kind), SourceKey: ref.SourceKey}
}
