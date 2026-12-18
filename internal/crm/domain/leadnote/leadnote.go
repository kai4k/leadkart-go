// Package leadnote defines the LeadNote aggregate: a line of text a person wrote about a lead.
//
// A note is append-only. It has no edit and no delete (ADR 0071: the company's records are kept);
// a correction is a newer note. The type exposes no method that changes it, the repository only adds
// and reads, the table's RLS has no UPDATE or DELETE policy and the application role holds SELECT and
// INSERT on it only (pg.TablePrivilegeExceptions). A note may sit on a lead in any stage, a lost or a
// converted one included: what was said about a lead stays sayable.
//
// A LeadNote is independent of CrmLead (it holds the lead's id, nothing else), as CallLog is, so a
// busy lead's row is not locked by people writing about it.
package leadnote

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is returned (wrapped) by the factories on an invariant violation.
var ErrInvalid = errs.New(errs.KindInvalidInput, "lead_note", "invalid lead note")

// MaxBodyChars is the longest note, in characters; the column's CHECK says the same.
const MaxBodyChars = 2000

// ID is the note's primary key, a UUIDv7 string.
type ID string

// IsZero reports whether the ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// LeadNote is the aggregate root. It has no method that changes it after construction.
type LeadNote struct {
	id        ID
	tenantID  tenant.ID
	leadID    crmlead.ID
	body      string
	createdBy string
	byName    string
	importID  string
	sourceKey string
	createdAt time.Time

	events []Event
}

func uuidField(name, v string) error {
	if v == "" {
		return fmt.Errorf("%w: %s required", ErrInvalid, name)
	}
	if _, err := uuid.Parse(v); err != nil {
		return fmt.Errorf("%w: %s not a valid uuid", ErrInvalid, name)
	}
	return nil
}

// New is a note a member typed on a lead, written at createdAt.
func New(id ID, tenantID tenant.ID, leadID crmlead.ID, body, createdBy string, createdAt time.Time) (*LeadNote, error) {
	for name, v := range map[string]string{"id": id.String(), "tenant id": tenantID.String(), "lead id": leadID.String(), "author": createdBy} {
		if err := uuidField(name, v); err != nil {
			return nil, err
		}
	}
	body, err := fieldcheck.Text(ErrInvalid, "body", body, MaxBodyChars, false)
	if err != nil {
		return nil, err
	}
	if createdAt.IsZero() {
		return nil, fmt.Errorf("%w: created_at required", ErrInvalid)
	}
	n := &LeadNote{id: id, tenantID: tenantID, leadID: leadID, body: body, createdBy: createdBy, createdAt: createdAt}
	n.events = append(n.events, AddedEvent{NoteID: id, LeadID: leadID, TenantID: tenantID, By: createdBy, At: createdAt})
	return n, nil
}

// NewImported is a note the company's lead workbook carried: the row's source key and the import
// identify it, so the same row replayed is the same note. byName is the author's name as the file
// wrote it, kept when no member matched it; createdBy is the member the note is filed under (the
// importer when none matched).
func NewImported(id ID, tenantID tenant.ID, leadID crmlead.ID, body, createdBy, byName, importID, sourceKey string, createdAt time.Time) (*LeadNote, error) {
	if err := uuidField("import id", importID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(sourceKey) == "" {
		return nil, fmt.Errorf("%w: source key required", ErrInvalid)
	}
	byName, err := fieldcheck.Text(ErrInvalid, "by_name", byName, 200, true)
	if err != nil {
		return nil, err
	}
	n, err := New(id, tenantID, leadID, body, createdBy, createdAt)
	if err != nil {
		return nil, err
	}
	n.byName, n.importID, n.sourceKey = byName, importID, sourceKey
	return n, nil
}

// Snapshot is what the repository reads back.
type Snapshot struct {
	ID                    ID
	TenantID              tenant.ID
	LeadID                crmlead.ID
	Body                  string
	CreatedByMembershipID string
	ByName                string
	ImportID              string
	SourceKey             string
	CreatedAt             time.Time
}

// UnmarshalFromDB rebuilds a note from persistence; it validates nothing and raises no event.
func UnmarshalFromDB(s Snapshot) *LeadNote {
	return &LeadNote{id: s.ID, tenantID: s.TenantID, leadID: s.LeadID, body: s.Body, createdBy: s.CreatedByMembershipID,
		byName: s.ByName, importID: s.ImportID, sourceKey: s.SourceKey, createdAt: s.CreatedAt}
}

// ID returns the note's id.
func (n *LeadNote) ID() ID { return n.id }

// TenantID returns the owning company.
func (n *LeadNote) TenantID() tenant.ID { return n.tenantID }

// LeadID returns the lead the note is about.
func (n *LeadNote) LeadID() crmlead.ID { return n.leadID }

// Body returns the text.
func (n *LeadNote) Body() string { return n.body }

// CreatedByMembershipID returns the member the note is filed under.
func (n *LeadNote) CreatedByMembershipID() string { return n.createdBy }

// ByName returns the author's name as an import wrote it; empty for a typed note.
func (n *LeadNote) ByName() string { return n.byName }

// ImportID returns the import that carried the note; empty for a typed note.
func (n *LeadNote) ImportID() string { return n.importID }

// SourceKey returns the workbook row's key; empty for a typed note.
func (n *LeadNote) SourceKey() string { return n.sourceKey }

// CreatedAt returns when the note was written.
func (n *LeadNote) CreatedAt() time.Time { return n.createdAt }

// PullEvents drains the recorded events.
func (n *LeadNote) PullEvents() []Event {
	out := n.events
	n.events = nil
	return out
}
