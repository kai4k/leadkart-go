package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry"
)

// webChannel is the channel of a lead that came through the company's own form.
const webChannel = "website"

// SubmitWebEnquiryCommand is what a stranger sent through the form at FormKey.
type SubmitWebEnquiryCommand struct {
	FormKey    string
	Submission webenquiry.Submission
}

// SubmitWebEnquiryHandler keeps an enquiry and, for a phone the company does not hold, opens an unassigned lead (the
// distribution rules then route it).
type SubmitWebEnquiryHandler struct {
	settings     leadsettings.Repository
	leads        crmlead.Repository
	phones       crmlead.PhoneFinder
	enquiries    webenquiry.Repository
	uow          pg.TenantUnitOfWork
	now          func() time.Time
	newLeadID    func() crmlead.ID
	newEnquiryID func() string
}

// NewSubmitWebEnquiryHandler wires the handler.
func NewSubmitWebEnquiryHandler(
	settings leadsettings.Repository, leads crmlead.Repository, phones crmlead.PhoneFinder, enquiries webenquiry.Repository,
	uow pg.TenantUnitOfWork, now func() time.Time, newLeadID func() crmlead.ID, newEnquiryID func() string,
) SubmitWebEnquiryHandler {
	if settings == nil || leads == nil || phones == nil || enquiries == nil || uow == nil || now == nil || newLeadID == nil || newEnquiryID == nil {
		panic("command: NewSubmitWebEnquiryHandler all dependencies required")
	}
	return SubmitWebEnquiryHandler{settings: settings, leads: leads, phones: phones, enquiries: enquiries, uow: uow, now: now, newLeadID: newLeadID, newEnquiryID: newEnquiryID}
}

// Handle answers the same for a new phone and a held one: the sender learns nothing of the company's leads. An unknown or
// retired key is leadsettings.ErrNotFound.
func (h SubmitWebEnquiryHandler) Handle(ctx context.Context, cmd SubmitWebEnquiryCommand) error {
	sub, err := cmd.Submission.Validate()
	if err != nil {
		return err
	}
	tid, err := h.settings.GetTenantByWebFormKey(ctx, cmd.FormKey)
	if err != nil {
		return fmt.Errorf("submit web enquiry: %w", err)
	}
	err = h.store(ctx, tid, sub)
	if errors.Is(err, crmlead.ErrPhoneTaken) { // a rival took the phone meanwhile: the enquiry now belongs to its lead
		err = h.store(ctx, tid, sub)
	}
	if err != nil {
		return fmt.Errorf("submit web enquiry: %w", err)
	}
	return nil
}

func (h SubmitWebEnquiryHandler) store(ctx context.Context, tid tenancy.ID, sub webenquiry.Submission) error {
	now := h.now()
	return h.uow.WithinTenantTx(ctx, tid, func(ctx context.Context) error {
		var (
			leadID   crmlead.ID
			existing bool
		)
		holder, err := h.phones.FindByPhone(ctx, tid, sub.Phone, "")
		switch {
		case err == nil:
			leadID, existing = holder.LeadID, true
		case errors.Is(err, crmlead.ErrNotFound):
			l, err := crmlead.NewManual(h.newLeadID(), tid, crmlead.Profile{
				ContactName: sub.Name, PhoneE164: sub.Phone, City: sub.City, Pincode: sub.Pincode, Channel: webChannel,
			}, "", now)
			if err != nil {
				return err
			}
			if err := h.leads.Add(ctx, l); err != nil {
				return fmt.Errorf("persist lead: %w", err)
			}
			leadID = l.ID()
		default:
			return fmt.Errorf("look up phone: %w", err)
		}
		enquiry, err := webenquiry.New(webenquiry.ID(h.newEnquiryID()), tid, leadID, sub, existing, now)
		if err != nil {
			return err
		}
		return h.enquiries.Add(ctx, enquiry)
	})
}
