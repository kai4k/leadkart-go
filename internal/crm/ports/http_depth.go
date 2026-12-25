package ports

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/contactperson"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadlicence"
)

// LeadContactRequest is the body of a contact add or edit.
type LeadContactRequest struct {
	Name      string `json:"name"`
	Role      string `json:"role"`
	PhoneE164 string `json:"phone_e164"`
	Email     string `json:"email"`
}

// LeadContactDto is one other contact of a lead; a deactivated one stays listed.
type LeadContactDto struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Role      string    `json:"role,omitzero"`
	PhoneE164 string    `json:"phone_e164,omitzero"`
	Email     string    `json:"email,omitzero"`
	Active    bool      `json:"active"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// LeadContactsResponse is GET /crm/leads/{leadId}/contacts.
type LeadContactsResponse struct {
	Items []LeadContactDto `json:"items"`
}

// CreateLeadContactResponse is the 201 of a contact add.
type CreateLeadContactResponse struct {
	ID string `json:"id"`
}

// LeadLicenceDto is one drug licence; dates are YYYY-MM-DD, an absent valid_to is an unknown expiry.
type LeadLicenceDto struct {
	Number    string   `json:"number"`
	Forms     []string `json:"forms"`
	ValidFrom string   `json:"valid_from,omitzero"`
	ValidTo   string   `json:"valid_to,omitzero"`
	Active    bool     `json:"active"`
}

// ReplaceLeadLicencesRequest is the lead's whole active set; `active` on an item is ignored.
type ReplaceLeadLicencesRequest struct {
	Items []LeadLicenceDto `json:"items"`
}

// LeadLicencesResponse is GET and PUT /crm/leads/{leadId}/licences.
type LeadLicencesResponse struct {
	Items []LeadLicenceDto `json:"items"`
}

// DuplicateLeadDto is one possible duplicate; reasons say what matched.
type DuplicateLeadDto struct {
	ID                   string   `json:"id"`
	ContactName          string   `json:"contact_name"`
	PhoneE164            string   `json:"phone_e164,omitzero"`
	City                 string   `json:"city,omitzero"`
	GSTIN                string   `json:"gstin,omitzero"`
	Stage                string   `json:"stage"`
	AssigneeMembershipID string   `json:"assignee_membership_id,omitzero"`
	Reasons              []string `json:"reasons"`
}

// LeadDuplicatesResponse lists the caller's visible matches and counts the ones outside their scope.
type LeadDuplicatesResponse struct {
	Items         []DuplicateLeadDto `json:"items"`
	HiddenMatches int                `json:"hidden_matches"`
}

// MergeLeadRequest names the duplicate merged into the lead of the path.
type MergeLeadRequest struct {
	LoserID string `json:"loser_id"`
}

// depthCall is the tenant and scope every depth handler starts with.
func depthCall(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (tenancy.ID, []string, bool) {
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", nil, false
	}
	scope, ok := scopeOr500(w, r, log, a)
	return tenancy.ID(effTenant), scope, ok
}

// depthLead is depthCall for a route under one lead.
func depthLead(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (command.LeadRef, bool) {
	id, ok := parseLeadID(w, r)
	if !ok {
		return command.LeadRef{}, false
	}
	tid, scope, ok := depthCall(w, r, log, a)
	return command.LeadRef{TenantID: tid, LeadID: id, OnlyAssignedTo: scope}, ok
}

func decodeBody(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
		return false
	}
	return true
}

// writeDepthErr maps a failed contact, licence or duplicate call (err is never nil).
func writeDepthErr(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	switch {
	case errors.Is(err, command.ErrLeadNotFound), errors.Is(err, query.ErrLeadNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
	case errors.Is(err, contactperson.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeContactNotFound, "")
	case httpanswer.WriteInputRefusal(w, err):
	case errors.Is(err, contactperson.ErrInvalid), errors.Is(err, leadlicence.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidBody, err.Error())
	default:
		mapMutationErr(w, log, r, err, op)
	}
}

func contactDetails(q LeadContactRequest) contactperson.Details {
	return contactperson.Details{Name: q.Name, Role: q.Role, PhoneE164: q.PhoneE164, Email: q.Email}
}

func handleGetLeadContacts(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := depthLead(w, r, log, a)
		if !ok {
			return
		}
		contacts, err := a.Queries.LeadDepth.Contacts(r.Context(), ref.TenantID, ref.LeadID, ref.OnlyAssignedTo)
		if err != nil {
			writeDepthErr(w, log, r, err, "list contacts")
			return
		}
		out := LeadContactsResponse{Items: make([]LeadContactDto, 0, len(contacts))}
		for _, c := range contacts {
			s := c.Snapshot()
			out.Items = append(out.Items, LeadContactDto{
				ID: s.ID.String(), Name: s.Details.Name, Role: s.Details.Role, PhoneE164: s.Details.PhoneE164, Email: s.Details.Email,
				Active: s.Active, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleAddLeadContact(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := depthLead(w, r, log, a)
		var req LeadContactRequest
		if !ok || !decodeBody(w, r, &req) {
			return
		}
		c, err := a.Commands.LeadContacts.Add(r.Context(), ref, contactDetails(req))
		if err != nil {
			writeDepthErr(w, log, r, err, "add contact")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreateLeadContactResponse{ID: c.Snapshot().ID.String()})
	})
}

func contactID(w http.ResponseWriter, r *http.Request) (contactperson.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("contactId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeContactNotFound, "")
	}
	return contactperson.ID(id), ok
}

func handleUpdateLeadContact(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := depthLead(w, r, log, a)
		if !ok {
			return
		}
		id, ok := contactID(w, r)
		var req LeadContactRequest
		if !ok || !decodeBody(w, r, &req) {
			return
		}
		if err := a.Commands.LeadContacts.Update(r.Context(), ref, id, contactDetails(req)); err != nil {
			writeDepthErr(w, log, r, err, "update contact")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func handleDeactivateLeadContact(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := depthLead(w, r, log, a)
		if !ok {
			return
		}
		id, ok := contactID(w, r)
		if !ok {
			return
		}
		if err := a.Commands.LeadContacts.Deactivate(r.Context(), ref, id); err != nil {
			writeDepthErr(w, log, r, err, "deactivate contact")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func writeLeadLicences(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, ref command.LeadRef) {
	licences, err := a.Queries.LeadDepth.Licences(r.Context(), ref.TenantID, ref.LeadID, ref.OnlyAssignedTo)
	if err != nil {
		writeDepthErr(w, log, r, err, "list licences")
		return
	}
	day := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.Format(time.DateOnly)
	}
	out := LeadLicencesResponse{Items: make([]LeadLicenceDto, 0, len(licences))}
	for _, l := range licences {
		out.Items = append(out.Items, LeadLicenceDto{
			Number: l.Number, Forms: append([]string{}, l.Forms...), ValidFrom: day(l.ValidFrom), ValidTo: day(l.ValidTo), Active: l.Active,
		})
	}
	httpanswer.WriteJSON(w, http.StatusOK, out)
}

func licencesOf(req ReplaceLeadLicencesRequest) ([]leadlicence.Licence, error) {
	day := func(s string) (*time.Time, error) {
		var out *time.Time // nil: the date is not known
		if s != "" {
			t, err := time.Parse(time.DateOnly, s)
			if err != nil {
				return nil, fmt.Errorf("%w: dates are YYYY-MM-DD", leadlicence.ErrInvalid)
			}
			out = &t
		}
		return out, nil
	}
	out := make([]leadlicence.Licence, 0, len(req.Items))
	for _, i := range req.Items {
		from, err := day(i.ValidFrom)
		if err != nil {
			return nil, err
		}
		to, err := day(i.ValidTo)
		if err != nil {
			return nil, err
		}
		out = append(out, leadlicence.Licence{Number: i.Number, Forms: i.Forms, ValidFrom: from, ValidTo: to})
	}
	return out, nil
}

func handleGetLeadLicences(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ref, ok := depthLead(w, r, log, a); ok {
			writeLeadLicences(w, log, r, a, ref)
		}
	})
}

func handleReplaceLeadLicences(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := depthLead(w, r, log, a)
		var req ReplaceLeadLicencesRequest
		if !ok || !decodeBody(w, r, &req) {
			return
		}
		active, err := licencesOf(req)
		if err == nil {
			err = a.Commands.LeadLicences.Replace(r.Context(), ref, active)
		}
		if err != nil {
			writeDepthErr(w, log, r, err, "replace licences")
			return
		}
		writeLeadLicences(w, log, r, a, ref)
	})
}

func writeDuplicates(w http.ResponseWriter, d query.Duplicates) {
	out := LeadDuplicatesResponse{Items: make([]DuplicateLeadDto, 0, len(d.Items)), HiddenMatches: d.HiddenMatches}
	for _, l := range d.Items {
		out.Items = append(out.Items, DuplicateLeadDto(l))
	}
	httpanswer.WriteJSON(w, http.StatusOK, out)
}

func handleLeadDuplicates(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := depthLead(w, r, log, a)
		if !ok {
			return
		}
		d, err := a.Queries.LeadDepth.DuplicatesOfLead(r.Context(), ref.TenantID, ref.LeadID, ref.OnlyAssignedTo)
		if err != nil {
			writeDepthErr(w, log, r, err, "find duplicates")
			return
		}
		writeDuplicates(w, d)
	})
}

// handleDetailDuplicates is GET /api/v1/crm/lead-duplicates: the check the create form runs before saving.
func handleDetailDuplicates(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, scope, ok := depthCall(w, r, log, a)
		if !ok {
			return
		}
		q := r.URL.Query()
		d, err := a.Queries.LeadDepth.DuplicatesOfDetails(r.Context(), tid, query.DuplicateDetails{
			Phone: q.Get("phone"), GSTIN: q.Get("gstin"), Name: q.Get("name"), City: q.Get("city"),
		}, scope)
		if err != nil {
			writeDepthErr(w, log, r, err, "find duplicates")
			return
		}
		writeDuplicates(w, d)
	})
}

func handleMergeLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := depthLead(w, r, log, a)
		var req MergeLeadRequest
		if !ok || !decodeBody(w, r, &req) {
			return
		}
		loser, ok := authn.CanonicalID(req.LoserID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidLeadID, "loser_id must be a UUID")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		err := a.Commands.MergeLeads.Handle(r.Context(), command.MergeLeadsCommand{Ref: ref, Loser: crmlead.ID(loser), By: c.MembershipID})
		if errors.Is(err, command.ErrTooManyMerged) {
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeTooManyMerged, err.Error())
			return
		}
		writeLeadResult(w, log, r, a, ref.TenantID, ref.LeadID, "merge lead", err)
	})
}

func handleUndoConversion(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := depthLead(w, r, log, a)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		err := a.Commands.ConversionUndo.Request(r.Context(), ref, c.MembershipID)
		writeLeadResult(w, log, r, a, ref.TenantID, ref.LeadID, "undo conversion", err)
	})
}
