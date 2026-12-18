package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The row members that name a customer's owner, and the notes about them (lane OW).
const (
	fieldOwnerMobile = "owner_mobile"
	fieldOwnerEmail  = "owner_email"
	// NoteNoMember: no current member of the company holds the owner key yet; the customer waits for one
	// (the key is quoted masked: ****NNNN for a mobile, r***@domain for an email).
	NoteNoMember = "no_member"
	// NoteOwnerConflict: the Owner mobile names another member than the Owner email; the email won.
	NoteOwnerConflict = "owner_conflict"
)

// OwnerMatches are the current members holding owner keys: by mobile (E.164) and by email (lower case).
type OwnerMatches struct {
	ByMobile map[string]string
	ByEmail  map[string]string
}

// memberOf is the member the keys name: the email's holder wins over the mobile's; "" for nobody.
func (m OwnerMatches) memberOf(k crmlead.OwnerKeys) string {
	if member := m.ByEmail[k.Email]; k.Email != "" && member != "" {
		return member
	}
	if k.Mobile == "" {
		return ""
	}
	return m.ByMobile[k.Mobile]
}

// OwnerDirectory is Identity's answer to who owns an imported customer (lane OW), bound at the composition
// root: the current (not left) members of the company holding owner keys, and the keys members hold.
type OwnerDirectory interface {
	MembersByOwnerKeys(ctx context.Context, tenantID tenant.ID, keys crmlead.OwnerKeySet) (OwnerMatches, error)
	OwnerKeysOf(ctx context.Context, tenantID tenant.ID, members []string) (map[string]crmlead.OwnerKeys, error)
}

// errOwnersNotWired is a row naming an owner on a handler built without [ImportCustomersHandler.WithOwners].
var errOwnersNotWired = errors.New("crm import: a row names an owner but no owner directory is wired")

// ownerStep is the owner step both workbook imports of CRM share (lane OW): the directory the Owner mobile and
// Owner email are matched in, and the assignment history the import's assignments are written to.
type ownerStep struct {
	owners       OwnerDirectory
	history      assignmenthistory.Repository
	newHistoryID func() assignmenthistory.ID
}

// newOwnerStep wires the owner step; every dependency is required.
func newOwnerStep(dir OwnerDirectory, history assignmenthistory.Repository, newHistoryID func() assignmenthistory.ID) ownerStep {
	if dir == nil || history == nil || newHistoryID == nil {
		panic("command: WithOwners all dependencies required")
	}
	return ownerStep{owners: dir, history: history, newHistoryID: newHistoryID}
}

// WithOwners wires the owner step of the import (lane OW): the directory the Owner mobile and Owner email
// are matched in, and the assignment history the import's assignments are written to. Production always
// wires it; a handler without it refuses a row that names an owner.
func (h ImportCustomersHandler) WithOwners(dir OwnerDirectory, history assignmenthistory.Repository, newHistoryID func() assignmenthistory.ID) ImportCustomersHandler {
	h.ownerStep = newOwnerStep(dir, history, newHistoryID)
	return h
}

// rowOwner is what a row says of its owner: the keys it names (each normalised, or empty with a note).
type rowOwner struct {
	keys  crmlead.OwnerKeys
	notes []completeness.Note
}

// readOwner normalises a row's Owner mobile and Owner email; a value that is none is a note, never a hold,
// quoting it masked as every owner note does (review M+-2: a typo'd number is still a person's number).
func readOwner(mobile, mail string) rowOwner {
	var o rowOwner
	if s := strings.TrimSpace(mobile); s != "" {
		if n, ok := phone.ParseIndianMobile(s); ok {
			o.keys.Mobile = n.String()
		} else {
			o.notes = append(o.notes, completeness.DroppedNote(fieldOwnerMobile, completeness.NoteInvalid, maskMobile(s)))
		}
	}
	if s := strings.TrimSpace(mail); s != "" {
		if a, err := email.New(s); err == nil {
			o.keys.Email = a.String()
		} else {
			o.notes = append(o.notes, completeness.DroppedNote(fieldOwnerEmail, completeness.NoteInvalid, maskEmail(s)))
		}
	}
	return o
}

// settleOwners is the owner step of decide (lane OW), for the rows that landed: a current member holding the
// row's Owner email, else its Owner mobile, gets the customer (the email wins over a mobile naming another
// member, with a note); a key nobody holds is the customer's wait ([crmlead.CrmLead.AwaitOwner]) with a
// masked note. The row's gaps and state follow (a customer nobody owns misses its owner). The assignments
// ride the import id as their batch. One directory read per chunk.
func (h ownerStep) settleOwners(ctx context.Context, tenantID tenant.ID, importID uuid.UUID, ownerOf func(i int) (mobile, mail string), out []bulkimport.Landed, made []*crmlead.CrmLead, now time.Time) error {
	byID := make(map[string]*crmlead.CrmLead, len(made))
	for _, l := range made {
		byID[l.ID().String()] = l
	}
	read := make(map[int]rowOwner, len(made))
	var keys crmlead.OwnerKeySet
	for i := range out {
		if byID[out[i].ID] == nil {
			continue
		}
		o := readOwner(ownerOf(i))
		read[i] = o
		if o.keys.Mobile != "" {
			keys.Mobiles = append(keys.Mobiles, o.keys.Mobile)
		}
		if o.keys.Email != "" {
			keys.Emails = append(keys.Emails, o.keys.Email)
		}
	}
	var matches OwnerMatches
	if !keys.IsEmpty() {
		if h.owners == nil {
			return errOwnersNotWired
		}
		var err error
		if matches, err = h.owners.MembersByOwnerKeys(ctx, tenantID, keys); err != nil {
			return fmt.Errorf("import customers: owners: %w", err)
		}
	}
	for i, o := range read {
		l := byID[out[i].ID]
		if err := settleOwner(l, o, matches, importID.String(), now); err != nil {
			return fmt.Errorf("import customers: row %d: %w", i, err)
		}
		out[i].Notes = append(out[i].Notes, ownerNotes(o, matches)...)
		out[i].AssigneeMembershipID = l.AssigneeMembershipID()
		out[i].MissingFields = l.MissingFields()
		out[i].State = bulkimport.StateCreated
		if len(out[i].MissingFields) > 0 {
			out[i].State = bulkimport.StateIncomplete
		}
	}
	return nil
}

// settleOwner gives l to the member o's keys name, or makes it wait on them.
func settleOwner(l *crmlead.CrmLead, o rowOwner, matches OwnerMatches, batch string, now time.Time) error {
	if o.keys.IsZero() {
		return nil
	}
	if err := l.AwaitOwner(o.keys); err != nil {
		return err
	}
	member := matches.memberOf(o.keys)
	if member == "" {
		return nil
	}
	_, err := l.ClaimOwner(o.keys, member, batch, now)
	return err
}

// ownerNotes are the notes of a row's owner keys: the invalid ones, a mobile overruled by the email, and a
// key nobody holds while nobody owns the customer.
func ownerNotes(o rowOwner, m OwnerMatches) []completeness.Note {
	notes := o.notes
	byEmail, byMobile := m.ByEmail[o.keys.Email], m.ByMobile[o.keys.Mobile]
	switch {
	case o.keys.Email != "" && byEmail != "" && o.keys.Mobile != "" && byMobile != "" && byMobile != byEmail:
		notes = append(notes, completeness.Note{Field: fieldOwnerMobile, Code: NoteOwnerConflict, Original: maskMobile(o.keys.Mobile)})
	case byEmail == "" && byMobile == "":
		if o.keys.Mobile != "" {
			notes = append(notes, completeness.Note{Field: fieldOwnerMobile, Code: NoteNoMember, Original: maskMobile(o.keys.Mobile)})
		}
		if o.keys.Email != "" {
			notes = append(notes, completeness.Note{Field: fieldOwnerEmail, Code: NoteNoMember, Original: maskEmail(o.keys.Email)})
		}
	}
	return notes
}

// maskMobile is a member's mobile as a note quotes it: the last four digits.
func maskMobile(m string) string {
	r := []rune(m)
	if len(r) <= 4 {
		return "****"
	}
	return "****" + string(r[len(r)-4:])
}

// maskEmail is a member's email as a note quotes it: the first character and the domain.
func maskEmail(e string) string {
	at := strings.LastIndexByte(e, '@')
	if at < 1 {
		return "***"
	}
	first, _ := utf8.DecodeRuneInString(e)
	return string(first) + "***" + e[at:]
}

// recordOwners writes the assignment history of the customers the chunk gave to their owner, in the
// chunk's transaction, after the customers (lane OW).
func (h ownerStep) recordOwners(ctx context.Context, tenantID tenant.ID, made []*crmlead.CrmLead, batch uuid.UUID, now time.Time) error {
	var entries []*assignmenthistory.Entry
	for _, l := range made {
		if l.AssigneeMembershipID() == "" {
			continue
		}
		e, err := ownerHistory(l, h.newHistoryID(), batch.String(), now)
		if err != nil {
			return err
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return nil
	}
	if h.history == nil {
		return errOwnersNotWired
	}
	if err := h.history.AddMany(ctx, tenantID, entries); err != nil {
		return fmt.Errorf("import customers: owner history: %w", err)
	}
	return nil
}

// ownerHistory is the history row of a customer given to its owner: assigned by whoever imported it (the
// member, or the LeadKart operator), reason import, in batch.
func ownerHistory(l *crmlead.CrmLead, id assignmenthistory.ID, batch string, now time.Time) (*assignmenthistory.Entry, error) {
	operator := ""
	if l.CreatedByMembershipID() == "" {
		operator = l.OperatorPersonID().String()
	}
	e, err := assignmenthistory.NewAs(id, l.TenantID(), l.ID(), "", l.AssigneeMembershipID(), l.CreatedByMembershipID(), operator,
		crmlead.ReasonImportOwner, l.AssignedAt(), now)
	if err != nil {
		return nil, fmt.Errorf("owner history of lead %s: %w", l.ID(), err)
	}
	return e.InBatch(batch)
}
