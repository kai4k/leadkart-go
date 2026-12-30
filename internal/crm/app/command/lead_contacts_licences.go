package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/contactperson"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadlicence"
)

// leadForCaller is the lead when the caller may see it, else ErrLeadNotFound.
func leadForCaller(ctx context.Context, leads crmlead.Repository, tenantID tenancy.ID, id crmlead.ID, onlyAssignedTo []string) (*crmlead.CrmLead, error) {
	lead, err := leads.GetByID(ctx, tenantID, id)
	switch {
	case errors.Is(err, crmlead.ErrNotFound):
		return nil, ErrLeadNotFound
	case err != nil:
		return nil, fmt.Errorf("crm: read lead: %w", err)
	case !leadInScope(lead, onlyAssignedTo):
		return nil, ErrLeadNotFound
	}
	return lead, nil
}

// LeadRef names a lead a caller acts on; OnlyAssignedTo is the caller's scope (nil = the whole company).
type LeadRef struct {
	TenantID       tenancy.ID
	LeadID         crmlead.ID
	OnlyAssignedTo []string
}

// LeadContacts adds, edits and deactivates the other contacts of a lead.
type LeadContacts struct {
	leads    crmlead.Repository
	contacts contactperson.Repository
	now      func() time.Time
	newID    func() contactperson.ID
}

// NewLeadContacts wires the handler.
func NewLeadContacts(leads crmlead.Repository, contacts contactperson.Repository, now func() time.Time, newID func() contactperson.ID) LeadContacts {
	if leads == nil || contacts == nil || now == nil || newID == nil {
		panic("command: NewLeadContacts needs leads, contacts, now and newID")
	}
	return LeadContacts{leads: leads, contacts: contacts, now: now, newID: newID}
}

// Add stores a new contact on the lead.
func (h LeadContacts) Add(ctx context.Context, ref LeadRef, d contactperson.Details) (*contactperson.Contact, error) {
	lead, err := leadForCaller(ctx, h.leads, ref.TenantID, ref.LeadID, ref.OnlyAssignedTo)
	if err != nil {
		return nil, err
	}
	if lead.Stage() == crmlead.StageMerged {
		return nil, crmlead.ErrMerged
	}
	c, err := contactperson.New(h.newID(), ref.TenantID, ref.LeadID, d, h.now())
	if err != nil {
		return nil, fmt.Errorf("crm add contact: %w", err)
	}
	if err := h.contacts.Add(ctx, c); err != nil {
		return nil, fmt.Errorf("crm add contact: persist: %w", err)
	}
	return c, nil
}

// Update replaces a contact's details.
func (h LeadContacts) Update(ctx context.Context, ref LeadRef, id contactperson.ID, d contactperson.Details) error {
	return h.change(ctx, ref, id, func(c *contactperson.Contact) (bool, error) { return c.Update(d, h.now()) })
}

// Deactivate retires a contact; it stays on the lead.
func (h LeadContacts) Deactivate(ctx context.Context, ref LeadRef, id contactperson.ID) error {
	return h.change(ctx, ref, id, func(c *contactperson.Contact) (bool, error) { return c.Deactivate(h.now()), nil })
}

func (h LeadContacts) change(ctx context.Context, ref LeadRef, id contactperson.ID, fn func(*contactperson.Contact) (bool, error)) error {
	if _, err := leadForCaller(ctx, h.leads, ref.TenantID, ref.LeadID, ref.OnlyAssignedTo); err != nil {
		return err
	}
	if err := h.contacts.UpdateByID(ctx, ref.TenantID, ref.LeadID, id, fn); err != nil {
		return fmt.Errorf("crm change contact: %w", err)
	}
	return nil
}

// LeadLicences keeps a lead's drug licences.
type LeadLicences struct {
	leads    crmlead.Repository
	licences leadlicence.Repository
	now      func() time.Time
}

// NewLeadLicences wires the handler.
func NewLeadLicences(leads crmlead.Repository, licences leadlicence.Repository, now func() time.Time) LeadLicences {
	if leads == nil || licences == nil || now == nil {
		panic("command: NewLeadLicences needs leads, licences and now")
	}
	return LeadLicences{leads: leads, licences: licences, now: now}
}

// Replace sets the lead's active licences.
func (h LeadLicences) Replace(ctx context.Context, ref LeadRef, active []leadlicence.Licence) error {
	lead, err := leadForCaller(ctx, h.leads, ref.TenantID, ref.LeadID, ref.OnlyAssignedTo)
	if err != nil {
		return err
	}
	if lead.Stage() == crmlead.StageMerged {
		return crmlead.ErrMerged
	}
	err = h.licences.UpdateByID(ctx, ref.TenantID, ref.LeadID, func(s *leadlicence.Set) (bool, error) {
		return s.Replace(active, h.now())
	})
	if err != nil {
		return fmt.Errorf("crm replace licences: %w", err)
	}
	return nil
}

// ImportFromProfiles turns the licence numbers written on the leads' profiles into licence records.
func (h LeadLicences) ImportFromProfiles(ctx context.Context, tenantID tenancy.ID, leadIDs []crmlead.ID) error {
	for _, id := range leadIDs {
		if err := h.importProfile(ctx, tenantID, id); err != nil {
			return err
		}
	}
	return nil
}

// shortcut: one read and one locked write per lead of an import chunk; batch when chunks outgrow the event deadline.
func (h LeadLicences) importProfile(ctx context.Context, tenantID tenancy.ID, id crmlead.ID) error {
	lead, err := h.leads.GetByID(ctx, tenantID, id)
	if errors.Is(err, crmlead.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("crm import licences: read lead: %w", err)
	}
	text := lead.Profile().DrugLicenceNumbers
	if text == "" {
		return nil
	}
	numbers := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' })
	if err := h.licences.UpdateByID(ctx, tenantID, id, func(s *leadlicence.Set) (bool, error) {
		return s.AddImported(numbers, h.now()), nil
	}); err != nil {
		return fmt.Errorf("crm import licences: %w", err)
	}
	return nil
}
