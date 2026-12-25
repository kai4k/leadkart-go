package crmlead

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ErrGSTINInvalid is a customer GSTIN that is not a GSTIN (common/gst); wrapped with [ErrInvalid].
var ErrGSTINInvalid = errors.New("gstin invalid")

// The customer-profile column bounds (Ruling 11); they mirror the CHECK constraints of crm.crm_leads.
const (
	// CustomerTextMax bounds AddressLine1, AddressLine2, DrugLicenceNumbers and ContactPerson, in
	// characters.
	CustomerTextMax = 200
)

// The field codes of a customer's gaps, in the order [CrmLead.MissingFields] lists them.
const (
	FieldPhone     = "phone"
	FieldPincode   = "pincode"
	FieldAddress   = "address"
	FieldStateCode = "state_code"
)

// GapFields is every field a customer may miss, in the order [CrmLead.MissingFields] lists them.
func GapFields() []string {
	return []string{FieldPhone, FieldPincode, FieldAddress, FieldStateCode, FieldOwner}
}

// NewImported constructs a customer a workbook import created from the row keyed origin.SourceKey: a lead at [StageConverted]
// (converted at now, by the importing member when there is one), source [SourceImported]. Only the
// name is required; the phone is optional and checked only when present, and one phone per company
// still holds when it is (the partial unique index). Every other profile rule of [New] holds. Its
// author is exactly one of createdByMembershipID and operator, the LeadKart staff person importing
// inside operator scope ([completeness.CheckAuthor], preflight H1). It records [Registered]: the
// adapter that stores a chunk batches its customers' events into one integration event. Returns
// [ErrInvalid] (wrapped) on violation.
func NewImported(id ID, tenantID tenancy.ID, p Profile, origin bulkimport.Origin, createdByMembershipID string, operator uuid.UUID, now time.Time) (*CrmLead, error) {
	st := ImportedState{Stage: StageConverted, Temperature: TemperatureWarm}
	l, err := buildImported(id, tenantID, p, origin, st, createdByMembershipID, operator, now)
	if err != nil {
		return nil, err
	}
	l.importKind = bulkimport.KindCustomers
	l.record(Registered{LeadID: id, TenantID: tenantID, Source: RegisteredImport, Origin: &origin, Stage: l.stage, At: now})
	l.recordCustomerPhone(now)
	return l, nil
}

// ImportedState is what a lead row of the leads workbook brings beyond the profile: where the lead stands, why
// it was lost (a lost lead only), and the next step the row names, which waits on the lead until its import
// event is taken in (a note and the next follow-up, [CrmLead.PendingNote], [CrmLead.PendingFollowUpAt]).
type ImportedState struct {
	Stage             Stage
	Temperature       Temperature
	LostReason        string
	PendingNote       string
	PendingFollowUpAt time.Time
}

// NewImportedLead constructs a lead a leads workbook import created: like [NewImported], at the stage and
// temperature the row says (converted: converted at now; lost: lost at now, with the row's reason, which is
// required). Returns [ErrInvalid] (wrapped) on violation.
func NewImportedLead(id ID, tenantID tenancy.ID, p Profile, origin bulkimport.Origin, st ImportedState, createdByMembershipID string, operator uuid.UUID, now time.Time) (*CrmLead, error) {
	l, err := buildImported(id, tenantID, p, origin, st, createdByMembershipID, operator, now)
	if err != nil {
		return nil, err
	}
	l.importKind = bulkimport.KindLeads
	l.record(Registered{LeadID: id, TenantID: tenantID, Source: RegisteredImport, Origin: &origin, Stage: l.stage, At: now})
	l.recordCustomerPhone(now)
	return l, nil
}

// buildImported is the validated imported lead the two factories share, before it records that it was registered.
func buildImported(id ID, tenantID tenancy.ID, p Profile, origin bulkimport.Origin, st ImportedState, createdByMembershipID string, operator uuid.UUID, now time.Time) (*CrmLead, error) {
	switch {
	case !st.Stage.IsValid():
		return nil, fmt.Errorf("%w: stage %q", ErrInvalid, st.Stage)
	case !st.Temperature.IsValid():
		return nil, fmt.Errorf("%w: temperature %q", ErrInvalid, st.Temperature)
	case st.Stage == StageLost && strings.TrimSpace(st.LostReason) == "":
		return nil, fmt.Errorf("%w: a lost lead carries its reason", ErrInvalid)
	case st.Stage != StageLost && st.LostReason != "":
		return nil, fmt.Errorf("%w: a reason belongs to a lost lead", ErrInvalid)
	}
	if err := textlimit.Bytes("reason", st.LostReason, lostReasonMax); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := textlimit.Chars("pending_note", st.PendingNote, PendingNoteMax); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := validateUUIDString("id", id.String()); err != nil {
		return nil, err
	}
	if err := validateUUIDString("tenant id", strings.TrimSpace(tenantID.String())); err != nil {
		return nil, err
	}
	if _, err := bulkimport.NewOrigin(origin.ImportID, origin.SourceKey); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := completeness.CheckAuthor(createdByMembershipID, operator); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	p = p.trimmed()
	if err := validateProfile(p, phoneOptional); err != nil {
		return nil, err
	}
	if now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	l := &CrmLead{
		id:                    id,
		tenantID:              tenantID,
		profile:               p,
		stage:                 st.Stage,
		temperature:           st.Temperature,
		origin:                &origin,
		pendingNote:           st.PendingNote,
		pendingFollowUpAt:     st.PendingFollowUpAt,
		createdAt:             now,
		createdByMembershipID: createdByMembershipID,
		operatorPersonID:      operator,
	}
	switch st.Stage {
	case StageConverted:
		l.convertedAt, l.convertedByMembershipID = now, createdByMembershipID
	case StageLost:
		l.lostAt, l.lostByMembershipID, l.lostReason = now, createdByMembershipID, st.LostReason
		l.lostReasonCode = LostOther // a workbook gives words only
	}
	return l, nil
}

// ImportID returns the workbook import that created the lead; "" for a lead not imported.
func (l *CrmLead) ImportID() string {
	if l.origin == nil {
		return ""
	}
	return l.origin.ImportID.String()
}

// ImportKind is the import kind that landed the lead: customers or leads; "" for a lead not imported, or read back.
func (l *CrmLead) ImportKind() bulkimport.Kind { return l.importKind }

// Origin returns the import and the source key the lead was landed under; nil for a lead not imported.
func (l *CrmLead) Origin() *bulkimport.Origin {
	if l.origin == nil {
		return nil
	}
	o := *l.origin
	return &o
}

// OperatorPersonID returns the LeadKart staff person who imported the lead inside operator scope;
// uuid.Nil otherwise.
func (l *CrmLead) OperatorPersonID() uuid.UUID { return l.operatorPersonID }

// MissingFields is the lead's gaps (computed, never stored), in [GapFields] order, each with what it
// blocks: no phone (calling), no pincode or address (dispatch), no state (quoting, invoicing). Named
// at ANY stage, because the actions enforce them at any stage (an order's customer need not be
// converted): the DTO's blocks are what the actions refuse on (review t4 I1, superseding preflight
// M13 for the DTO). The ?missing= filter and the counts still read the customers only (stage
// converted, their own partial index).
func (l *CrmLead) MissingFields() []completeness.Gap {
	p := l.profile
	var gaps []completeness.Gap
	for _, f := range []struct {
		field   string
		missing bool
	}{
		{FieldPhone, p.PhoneE164 == ""},
		{FieldPincode, p.Pincode == ""},
		{FieldAddress, p.AddressLine1 == ""},
		{FieldStateCode, p.StateCode == ""},
		// lane OW: a customer nobody owns (a lead before conversion sits in the pool: no gap).
		{FieldOwner, l.stage == StageConverted && l.assigneeMembershipID == ""},
	} {
		if f.missing {
			gaps = append(gaps, completeness.GapOf(completeness.KindCustomer, f.field))
		}
	}
	return gaps
}

// RequirePhone is nil when the lead has a phone, else the [*completeness.MissingError] of a call:
// a call or a WhatsApp needs a phone (spec, "calls and WhatsApp need a phone").
func (l *CrmLead) RequirePhone() error {
	if l.profile.PhoneE164 != "" {
		return nil
	}
	return &completeness.MissingError{
		Kind: completeness.KindCustomer, RecordID: l.id.String(), RecordName: l.profile.ContactName,
		Field: FieldPhone, Action: completeness.ActionCalling,
	}
}

// phonePolicyOf is the phone rule of an edit: a lead keeps needing its phone, but an imported
// customer, whose phone is optional until it has one.
func (l *CrmLead) phonePolicyOf() phonePolicy {
	if l.origin != nil {
		return phoneOptional
	}
	return phoneRequired
}

// validateCustomerColumns checks the customer-profile columns (Ruling 11): a GSTIN that is present is
// a GSTIN; the texts are at most [CustomerTextMax] characters.
func validateCustomerColumns(p Profile) error {
	if p.GSTIN != "" {
		if _, err := gst.New(p.GSTIN); err != nil {
			return fmt.Errorf("%w: %w: %w", ErrInvalid, ErrGSTINInvalid, err)
		}
	}
	for _, f := range []struct{ name, val string }{
		{"address_line1", p.AddressLine1}, {"address_line2", p.AddressLine2},
		{"drug_licence_numbers", p.DrugLicenceNumbers}, {"contact_person", p.ContactPerson},
	} {
		if err := textlimit.Chars(f.name, f.val, CustomerTextMax); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	return nil
}

// snapshotStreet is the address line 1 of a purchased lead: the Platform form's street, trimmed, cut
// to [CustomerTextMax] characters (the form does not bound it, and the ingest must never fail on it).
func snapshotStreet(street string) string {
	s := []rune(strings.TrimSpace(street))
	if len(s) > CustomerTextMax {
		s = s[:CustomerTextMax]
	}
	return strings.TrimSpace(string(s))
}

// snapshotGSTIN is the GSTIN of a purchased lead: the Platform form's GST number when it is a GSTIN,
// else "" (the ingest must never fail on it).
func snapshotGSTIN(number string) string {
	n := strings.ToUpper(strings.TrimSpace(number))
	if _, err := gst.New(n); err != nil {
		return ""
	}
	return n
}

// PendingNoteMax bounds the note an imported lead carries until its import event is taken in, in characters (the column's char_length).
const PendingNoteMax = 2000

// PendingNote is the note the lead's workbook row carried, waiting to become the lead's note; "" for none.
func (l *CrmLead) PendingNote() string { return l.pendingNote }

// PendingFollowUpAt is the next follow-up the lead's workbook row named, waiting to become a reminder; zero for none.
func (l *CrmLead) PendingFollowUpAt() time.Time { return l.pendingFollowUpAt }
