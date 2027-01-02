package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/contactperson"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadlicence"
)

// DuplicateKeys are the normalised details duplicates are looked up by; an empty one matches nothing.
type DuplicateKeys struct {
	Exclude                                 crmlead.ID
	PhoneKey, GSTINKey, NamePrefix, CityKey string
}

// DuplicateLead is a lead that may be the same customer.
type DuplicateLead struct {
	ID, ContactName, PhoneE164, City, GSTIN, Stage, AssigneeMembershipID string
	Reasons                                                              []string
}

// Duplicates are the candidates the caller may see, and how many more they may not.
type Duplicates struct {
	Items         []DuplicateLead
	HiddenMatches int
}

// DuplicateFinder reads duplicate candidates.
type DuplicateFinder interface {
	// ListDuplicates returns up to limit matches assigned to one of assignees (nil: every lead) and
	// counts the matches assigned to anyone else.
	ListDuplicates(ctx context.Context, tenantID tenancy.ID, keys DuplicateKeys, assignees []string, limit int) (visible []DuplicateLead, hidden int, err error)
}

const (
	maxDuplicates       = 10
	duplicateNamePrefix = 12
)

// DuplicateDetails are the details typed for a new lead, or read from an existing one.
type DuplicateDetails struct {
	Phone, GSTIN, Name, City string
}

func (d DuplicateDetails) keys() DuplicateKeys {
	var digits []rune
	for _, r := range d.Phone {
		if unicode.IsDigit(r) {
			digits = append(digits, r)
		}
	}
	k := DuplicateKeys{GSTINKey: strings.ToUpper(strings.TrimSpace(d.GSTIN)), CityKey: strings.ToLower(strings.TrimSpace(d.City))}
	if len(digits) >= 10 {
		k.PhoneKey = string(digits[len(digits)-10:])
	}
	name := []rune(strings.ToLower(strings.TrimSpace(d.Name)))
	k.NamePrefix = string(name[:min(len(name), duplicateNamePrefix)])
	return k
}

// LeadByIDReader reads the lead whose depth is asked for.
type LeadByIDReader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id crmlead.ID) (*crmlead.CrmLead, error)
}

// LeadContactLister reads a lead's other contacts.
type LeadContactLister interface {
	ListByLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) ([]*contactperson.Contact, error)
}

// LeadLicenceLister reads a lead's drug licences.
type LeadLicenceLister interface {
	ListByLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) ([]leadlicence.Licence, error)
}

// LeadDepthReader reads the contacts, licences and duplicates of leads.
type LeadDepthReader struct {
	leads    LeadByIDReader
	contacts LeadContactLister
	licences LeadLicenceLister
	finder   DuplicateFinder
}

// NewLeadDepthReader wires the reader.
func NewLeadDepthReader(leads LeadByIDReader, contacts LeadContactLister, licences LeadLicenceLister, finder DuplicateFinder) LeadDepthReader {
	if leads == nil || contacts == nil || licences == nil || finder == nil {
		panic("query: NewLeadDepthReader needs leads, contacts, licences and finder")
	}
	return LeadDepthReader{leads: leads, contacts: contacts, licences: licences, finder: finder}
}

func (h LeadDepthReader) visible(ctx context.Context, t tenancy.ID, id crmlead.ID, onlyAssignedTo []string) (*crmlead.CrmLead, error) {
	lead, err := h.leads.GetByID(ctx, t, id)
	switch {
	case errors.Is(err, crmlead.ErrNotFound):
		return nil, ErrLeadNotFound
	case err != nil:
		return nil, fmt.Errorf("crm: read lead: %w", err)
	case onlyAssignedTo != nil && !slices.Contains(onlyAssignedTo, lead.AssigneeMembershipID()):
		return nil, ErrLeadNotFound
	}
	return lead, nil
}

// Contacts lists a lead's other contacts.
func (h LeadDepthReader) Contacts(ctx context.Context, t tenancy.ID, id crmlead.ID, onlyAssignedTo []string) ([]*contactperson.Contact, error) {
	if _, err := h.visible(ctx, t, id, onlyAssignedTo); err != nil {
		return nil, err
	}
	out, err := h.contacts.ListByLead(ctx, t, id)
	if err != nil {
		return nil, fmt.Errorf("crm: list contacts: %w", err)
	}
	return out, nil
}

// Licences lists a lead's drug licences.
func (h LeadDepthReader) Licences(ctx context.Context, t tenancy.ID, id crmlead.ID, onlyAssignedTo []string) ([]leadlicence.Licence, error) {
	if _, err := h.visible(ctx, t, id, onlyAssignedTo); err != nil {
		return nil, err
	}
	out, err := h.licences.ListByLead(ctx, t, id)
	if err != nil {
		return nil, fmt.Errorf("crm: list licences: %w", err)
	}
	return out, nil
}

// DuplicatesOfLead lists the leads that may be the same customer as this one.
func (h LeadDepthReader) DuplicatesOfLead(ctx context.Context, t tenancy.ID, id crmlead.ID, onlyAssignedTo []string) (Duplicates, error) {
	lead, err := h.visible(ctx, t, id, onlyAssignedTo)
	if err != nil {
		return Duplicates{}, err
	}
	p := lead.Profile()
	k := DuplicateDetails{Phone: p.PhoneE164, GSTIN: p.GSTIN, Name: p.ContactName, City: p.City}.keys()
	k.Exclude = id
	return h.find(ctx, t, k, onlyAssignedTo)
}

// DuplicatesOfDetails lists the leads that may be the customer about to be entered.
func (h LeadDepthReader) DuplicatesOfDetails(ctx context.Context, t tenancy.ID, d DuplicateDetails, onlyAssignedTo []string) (Duplicates, error) {
	return h.find(ctx, t, d.keys(), onlyAssignedTo)
}

func (h LeadDepthReader) find(ctx context.Context, t tenancy.ID, k DuplicateKeys, onlyAssignedTo []string) (Duplicates, error) {
	out := Duplicates{Items: []DuplicateLead{}}
	found, hidden, err := h.finder.ListDuplicates(ctx, t, k, onlyAssignedTo, maxDuplicates)
	if err != nil {
		return out, fmt.Errorf("crm: find duplicates: %w", err)
	}
	out.Items, out.HiddenMatches = append(out.Items, found...), hidden
	return out, nil
}
