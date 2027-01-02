package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// ErrDuplicatePhone is matched (errors.Is) by [DuplicatePhoneError]: the phone is already held by
// another lead of the company.
var ErrDuplicatePhone = errors.New("crm: phone already held by another lead")

// DuplicatePhoneError names the lead that holds the phone and who it is assigned to, so the port can
// show the existing lead's id only to a caller whose scope covers it (LB-3).
type DuplicatePhoneError struct {
	ExistingLeadID               crmlead.ID
	ExistingAssigneeMembershipID string
}

func (e DuplicatePhoneError) Error() string { return ErrDuplicatePhone.Error() }

// Is makes errors.Is(err, ErrDuplicatePhone) true.
func (DuplicatePhoneError) Is(target error) bool { return target == ErrDuplicatePhone }

func duplicateOf(h crmlead.PhoneHolder) DuplicatePhoneError {
	return DuplicatePhoneError{ExistingLeadID: h.LeadID, ExistingAssigneeMembershipID: h.AssigneeMembershipID}
}

// refuseTakenPhone is nil when no other lead of the company holds phone, else the
// [DuplicatePhoneError] naming the holder.
func refuseTakenPhone(ctx context.Context, phones crmlead.PhoneFinder, tid tenancy.ID, phone string, except crmlead.ID) error {
	holder, err := phones.FindByPhone(ctx, tid, phone, except)
	switch {
	case errors.Is(err, crmlead.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("crm: look up phone: %w", err)
	default:
		return duplicateOf(holder)
	}
}

// ----- CreateLead -----------------------------------------------------------

// CreateLeadCommand is a lead a person typed in (LB-3). It starts in `new`, manual, assigned to its
// creator unless AssigneeMembershipID names someone else.
type CreateLeadCommand struct {
	TenantID              tenancy.ID
	Profile               crmlead.Profile
	CreatedByMembershipID string
	// AssigneeMembershipID, when set to someone other than the creator, is who receives the lead; it
	// must pass [assigneeRule] inside Scope (the same rule as POST /assign, ADR 0076 W5). The port has
	// already required crm.leads.assign for it.
	AssigneeMembershipID string
	// Scope is the caller's lead scope; the zero Scope hands a lead to nobody but the creator.
	Scope leadscope.Scope
}

// CreateLeadHandler creates a hand-entered lead, its first assignment and the history row of that
// assignment in one transaction.
type CreateLeadHandler struct {
	leads     crmlead.Repository
	phones    crmlead.PhoneFinder
	history   assignmenthistory.Repository
	settings  LeadSettingsReader
	uow       pg.TenantUnitOfWork
	members   CurrentMemberChecker
	now       func() time.Time
	newLeadID func() crmlead.ID
	newHistID func() assignmenthistory.ID
}

// NewCreateLeadHandler wires the handler; the ID factories are injected (TestArch_HandlersInjectIDFactory).
// members is required: the W5 check on an explicit assignee is never optional (RG2-M5).
func NewCreateLeadHandler(
	leads crmlead.Repository, phones crmlead.PhoneFinder, history assignmenthistory.Repository, settings LeadSettingsReader,
	uow pg.TenantUnitOfWork, members CurrentMemberChecker, now func() time.Time, newLeadID func() crmlead.ID, newHistID func() assignmenthistory.ID,
) CreateLeadHandler {
	if leads == nil || phones == nil || history == nil || settings == nil || uow == nil || members == nil || newLeadID == nil || newHistID == nil {
		panic("command: NewCreateLeadHandler leads, phones, history, settings, uow, members and the id factories required")
	}
	if now == nil {
		panic("command: NewCreateLeadHandler now required")
	}
	return CreateLeadHandler{leads: leads, phones: phones, history: history, settings: settings, uow: uow, members: members, now: now, newLeadID: newLeadID, newHistID: newHistID}
}

// Handle creates the lead and returns its id. The profile is judged first (a field refusal is the
// domain's), then the assignee, then, inside the transaction, the phone.
func (h CreateLeadHandler) Handle(ctx context.Context, cmd CreateLeadCommand) (crmlead.ID, error) {
	if cmd.TenantID.IsZero() {
		return "", errors.New("crm create_lead: tenant id required")
	}
	if cmd.CreatedByMembershipID == "" {
		return "", errors.New("crm create_lead: created-by membership id required")
	}
	now := h.now()
	l, err := crmlead.NewManual(h.newLeadID(), cmd.TenantID, cmd.Profile, cmd.CreatedByMembershipID, now)
	if err != nil {
		return "", err
	}
	assignee := cmd.AssigneeMembershipID
	if assignee == "" {
		assignee = cmd.CreatedByMembershipID
	} else if assignee != cmd.CreatedByMembershipID {
		ok, err := assigneeRule(h.members, cmd.Scope, cmd.TenantID)(ctx, assignee)
		if err != nil {
			return "", fmt.Errorf("crm create_lead: assignee eligibility: %w", err)
		}
		if !ok {
			return "", ErrAssigneeNotEligible
		}
	}
	if err := l.Assign(assignee, cmd.CreatedByMembershipID, "", now); err != nil {
		return "", err
	}
	entry, err := assignmenthistory.New(h.newHistID(), cmd.TenantID, l.ID(), "", assignee, cmd.CreatedByMembershipID, "", now, now)
	if err != nil {
		return "", fmt.Errorf("crm create_lead: history factory: %w", err)
	}
	err = h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		if err := checkCustomFields(ctx, h.settings, cmd.TenantID, l.Profile().CustomFields); err != nil {
			return err
		}
		if err := refuseTakenPhone(ctx, h.phones, cmd.TenantID, l.Profile().PhoneE164, ""); err != nil {
			return err
		}
		if err := h.leads.Add(ctx, l); err != nil {
			return fmt.Errorf("crm create_lead: persist: %w", err)
		}
		if err := h.history.Add(ctx, entry); err != nil {
			return fmt.Errorf("crm create_lead: history persist: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return l.ID(), nil
}

// ----- UpdateLeadProfile ----------------------------------------------------

// UpdateLeadProfileCommand is a partial edit of a lead's contact and profile (LB-4). Stage,
// temperature and owner keep their own commands.
type UpdateLeadProfileCommand struct {
	TenantID              tenancy.ID
	LeadID                crmlead.ID
	Patch                 crmlead.ProfilePatch
	ChangedByMembershipID string
	// OnlyAssignedTo is the caller's lead scope, as on every lead write: a lead outside it does not
	// exist for the caller. nil is unrestricted.
	OnlyAssignedTo []string
}

// UpdateLeadProfileHandler edits the profile in one transaction with the lead's row locked.
type UpdateLeadProfileHandler struct {
	leads    crmlead.Repository
	phones   crmlead.PhoneFinder
	settings LeadSettingsReader
	uow      pg.TenantUnitOfWork
	now      func() time.Time
}

// NewUpdateLeadProfileHandler wires the handler.
func NewUpdateLeadProfileHandler(leads crmlead.Repository, phones crmlead.PhoneFinder, settings LeadSettingsReader, uow pg.TenantUnitOfWork, now func() time.Time) UpdateLeadProfileHandler {
	if leads == nil || phones == nil || settings == nil || uow == nil {
		panic("command: NewUpdateLeadProfileHandler leads, phones, settings and uow required")
	}
	if now == nil {
		panic("command: NewUpdateLeadProfileHandler now required")
	}
	return UpdateLeadProfileHandler{leads: leads, phones: phones, settings: settings, uow: uow, now: now}
}

// Handle edits the lead. The lead's scope is judged first (404), then the phone, then the fields.
func (h UpdateLeadProfileHandler) Handle(ctx context.Context, cmd UpdateLeadProfileCommand) error {
	if cmd.TenantID.IsZero() || cmd.LeadID.IsZero() {
		return errors.New("crm update_lead_profile: tenant id and lead id required")
	}
	if cmd.ChangedByMembershipID == "" {
		return errors.New("crm update_lead_profile: changed-by membership id required")
	}
	now := h.now()
	err := h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		if v := cmd.Patch.CustomFields; v != nil {
			if err := checkCustomFields(ctx, h.settings, cmd.TenantID, *v); err != nil {
				return err
			}
		}
		return h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
			if !leadInScope(l, cmd.OnlyAssignedTo) {
				return false, crmlead.ErrNotFound
			}
			if phone := cmd.Patch.PhoneE164; phone != nil && *phone != l.Profile().PhoneE164 {
				if err := refuseTakenPhone(ctx, h.phones, cmd.TenantID, *phone, l.ID()); err != nil {
					return false, err
				}
			}
			return l.UpdateProfile(cmd.Patch, cmd.ChangedByMembershipID, now)
		})
	})
	return mapLeadError(err)
}
