package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

// handleCreateLead is POST /api/v1/crm/leads (LB-3): a lead a person typed in. It starts in `new`,
// manual, assigned to the creator unless assignee_membership_id names someone the caller may hand it to.
func handleCreateLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req CreateLeadRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields() // a field the route does not take is refused, never silently dropped
		if err := dec.Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON, or names a field this route does not take")
			return
		}
		assignee := ""
		if req.AssigneeMembershipID != "" {
			if assignee, ok = authn.CanonicalID(req.AssigneeMembershipID); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMembershipID, "assignee_membership_id must be a UUID")
				return
			}
		}
		// Handing the new lead to someone else is an assignment: it needs crm.leads.assign, as
		// POST /assign does (RG2-M5); crm.leads.manage alone creates leads for the caller only.
		if assignee != "" && !strings.EqualFold(assignee, c.MembershipID) &&
			!authn.Satisfies(r.Context(), permission.IdentityPermissions.Crm.Leads.Assign) {
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden, "assigning the lead to someone else needs crm.leads.assign")
			return
		}
		ls, err := resolveScope(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		id, err := a.Commands.CreateLead.Handle(r.Context(), command.CreateLeadCommand{
			TenantID: tid,
			Profile: crmlead.Profile{
				ContactName: req.ContactName, PhoneE164: strings.TrimSpace(req.PhoneE164),
				City: req.City, District: req.District, StateCode: req.StateCode, Pincode: strings.TrimSpace(req.Pincode),
				BusinessType: crmlead.BusinessType(req.BusinessType), MedicineSystem: crmlead.MedicineSystem(req.MedicineSystem),
				GSTIN: req.GSTIN, AddressLine1: req.AddressLine1, AddressLine2: req.AddressLine2,
				DrugLicenceNumbers: req.DrugLicenceNumbers, ContactPerson: req.ContactPerson,
				Channel: req.Channel, Campaign: req.Campaign, Tags: req.Tags, CustomFields: req.CustomFields,
				Extra: crmlead.ExtraProfile{Email: req.Email, PanNumber: req.PanNumber},
			},
			CreatedByMembershipID: c.MembershipID,
			AssigneeMembershipID:  assignee,
			Scope:                 ls,
		})
		if err != nil {
			if !writeLeadEditError(w, r, ls, err) {
				log.ErrorContext(r.Context(), "crm: create lead", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			}
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreateLeadResponse{ID: id.String()})
	})
}

// handleUpdateLead is PATCH /api/v1/crm/leads/{leadId} (LB-4): a partial edit of the contact and
// profile. It answers like every lead write (ADR 0074): 200 with the lead, 204 to a caller who may
// write but not read it.
func handleUpdateLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req UpdateLeadRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON, or names a field this route does not edit")
			return
		}
		patch := req.patch()
		if patch.IsEmpty() {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "send at least one field to change")
			return
		}
		ls, err := resolveScope(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		err = a.Commands.UpdateLeadProfile.Handle(r.Context(), command.UpdateLeadProfileCommand{
			TenantID: tid, LeadID: id, Patch: patch, ChangedByMembershipID: c.MembershipID,
			OnlyAssignedTo: scopeAssignees(ls),
		})
		if err != nil && writeLeadEditError(w, r, ls, err) {
			return
		}
		writeLeadResult(w, log, r, a, tid, id, "update lead", err)
	})
}

// patch maps the request to the domain's partial edit; an absent field stays nil.
func (q UpdateLeadRequest) patch() crmlead.ProfilePatch {
	p := crmlead.ProfilePatch{
		ContactName: q.ContactName, PhoneE164: q.PhoneE164, City: q.City, District: q.District,
		StateCode: q.StateCode, Pincode: q.Pincode,
		GSTIN: q.GSTIN, AddressLine1: q.AddressLine1, AddressLine2: q.AddressLine2,
		DrugLicenceNumbers: q.DrugLicenceNumbers, ContactPerson: q.ContactPerson,
		Email: q.Email, PanNumber: q.PanNumber,
		Channel: q.Channel, Campaign: q.Campaign, Tags: q.Tags, CustomFields: q.CustomFields,
	}
	if q.PhoneE164 != nil {
		trimmed := strings.TrimSpace(*q.PhoneE164)
		p.PhoneE164 = &trimmed
	}
	if q.Pincode != nil {
		trimmed := strings.TrimSpace(*q.Pincode)
		p.Pincode = &trimmed
	}
	if q.BusinessType != nil {
		bt := crmlead.BusinessType(*q.BusinessType)
		p.BusinessType = &bt
	}
	if q.MedicineSystem != nil {
		ms := crmlead.MedicineSystem(*q.MedicineSystem)
		p.MedicineSystem = &ms
	}
	return p
}

// writeLeadEditError answers the refusals the create and edit commands share (a duplicate phone,
// an assignee the caller may not choose, a field the web marks) and reports whether err was one of
// them; anything else is left to the caller.
func writeLeadEditError(w http.ResponseWriter, r *http.Request, ls leadscope.Scope, err error) bool {
	switch {
	case errors.Is(err, command.ErrLeadNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
	case errors.Is(err, command.ErrDuplicatePhone):
		writeDuplicatePhone(w, r, ls, err)
	case errors.Is(err, crmlead.ErrPhoneTaken):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeDuplicatePhone, "another lead of the company already holds this phone")
	case errors.Is(err, command.ErrAssigneeNotEligible):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible, "the new assignee must be a current member (not one who has left) inside your scope")
	case errors.Is(err, leadsettings.ErrInvalid):
		httpanswer.WriteInputRefusal(w, err)
	case errors.Is(err, textlimit.ErrInvalid):
		writeTooLong(w, err)
	case billingField(err) != "":
		writeBillingRefusal(w, err)
	case errors.Is(err, crmlead.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, profileErrorCode(err), err.Error())
	default:
		return false
	}
	return true
}

// profileErrorCode is the field code of a refused profile.
func profileErrorCode(err error) string {
	switch {
	case errors.Is(err, crmlead.ErrContactNameRequired):
		return errCodeContactNameRequired
	case errors.Is(err, crmlead.ErrPhoneInvalid):
		return errCodePhoneInvalid
	case errors.Is(err, crmlead.ErrPincodeInvalid):
		return errCodePincodeInvalid
	case errors.Is(err, crmlead.ErrStateCodeInvalid):
		return errCodeStateCodeInvalid
	case errors.Is(err, crmlead.ErrBusinessTypeInvalid):
		return errCodeBusinessTypeInvalid
	case errors.Is(err, crmlead.ErrMedicineSystemInvalid):
		return errCodeMedicineSystemInvalid
	case errors.Is(err, crmlead.ErrGSTINInvalid):
		return errCodeGSTINInvalid
	default:
		return errCodeInvalidBody
	}
}

// writeDuplicatePhone is 409 duplicate_phone. The existing lead's id is sent only to a caller who may
// read that lead: holds crm.leads.read and has the lead inside their scope; everyone else learns only
// that the number is taken.
func writeDuplicatePhone(w http.ResponseWriter, r *http.Request, ls leadscope.Scope, err error) {
	body := errorResponse{
		Type: httpanswer.ProblemType(errCodeDuplicatePhone), Title: http.StatusText(http.StatusConflict),
		Status: http.StatusConflict, Detail: "another lead of the company already holds this phone",
		Error: errCodeDuplicatePhone, Message: "another lead of the company already holds this phone",
	}
	if dup, ok := errors.AsType[command.DuplicatePhoneError](err); ok &&
		authn.Satisfies(r.Context(), permission.IdentityPermissions.Crm.Leads.Read) && ls.Allows(dup.ExistingAssigneeMembershipID) {
		body.ExistingLeadID = dup.ExistingLeadID.String()
	}
	httpanswer.WriteJSON(w, http.StatusConflict, body)
}

// billingRefusals are the billing-block refusals answered with the field at fault.
var billingRefusals = []struct {
	err         error
	field, code string
}{
	{crmlead.ErrGSTINStateMismatch, "state_code", "gstin_state_mismatch"},
	{crmlead.ErrGSTINPANMismatch, "pan_number", "gstin_pan_mismatch"},
	{crmlead.ErrPANInvalid, "pan_number", "invalid"},
	{crmlead.ErrEmailInvalid, "email", "invalid"},
}

// billingField is the body field err refuses, "" when it is no billing refusal.
func billingField(err error) string {
	for _, b := range billingRefusals {
		if errors.Is(err, b.err) {
			return b.field
		}
	}
	return ""
}

func writeBillingRefusal(w http.ResponseWriter, err error) {
	for _, b := range billingRefusals {
		if errors.Is(err, b.err) {
			httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, httpanswer.ErrCodeValidationFailed, err.Error(),
				map[string][]string{b.field: {b.code}})
			return
		}
	}
}
