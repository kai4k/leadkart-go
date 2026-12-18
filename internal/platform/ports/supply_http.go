package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// The supply console's contact routes. Every one is gated by platform.unverified_contacts.manage on a platform token (see
// AddRoutes): a company token, an operator working inside a company's scope included, never reaches them.

// formOf builds the lead form of a create or an edit; an invalid one is refused whole.
func formOf(req CreateUnverifiedContactRequest) (leadform.Form, error) {
	return leadform.New(leadform.Input{
		ContactName: req.ContactName, MobileE164: req.MobileE164, Email: req.Email, Pincode: req.Pincode, City: req.City,
		District: req.District, State: req.State, Street: req.Street, HasDrugLicence: req.HasDrugLicence, HasGst: req.HasGst,
		GstNumber: req.GstNumber, HasPan: req.HasPan, PanNumber: req.PanNumber, BusinessType: leadform.BusinessType(req.BusinessType),
		MedicineSystem: leadform.MedicineSystem(req.MedicineSystem), ProductRanges: req.ProductRanges, DosageForms: req.DosageForms,
		OrderValue: leadform.OrderValue(req.OrderValue), BuyTimeline: leadform.BuyTimeline(req.BuyTimeline),
	})
}

// writeLeadFormFault answers an invalid form: 422 validation_failed with errors[field] = [code] (the domain refuses with a typed
// field error, httpanswer.WriteInputRefusal writes it, and no value the caller sent is in the answer). A refusal that names no
// field is 422 invalid_lead_form.
func writeLeadFormFault(w http.ResponseWriter, err error) {
	if httpanswer.WriteInputRefusal(w, err) {
		return
	}
	httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeInvalidLeadForm, "the lead form is invalid")
}

// duplicateProblem is the 409 contact_duplicate body: the RFC 9457 problem plus who holds the number.
type duplicateProblem struct {
	httpanswer.Problem
	HolderKind string `json:"holder_kind"`
	HolderID   string `json:"holder_id"`
}

// writeDuplicate answers a mobile number another contact or a lead holds; it reports false for any other error.
func writeDuplicate(w http.ResponseWriter, err error) bool {
	var dup *unverifiedcontact.DuplicateError
	if !errors.As(err, &dup) {
		return false
	}
	httpanswer.WriteJSON(w, http.StatusConflict, duplicateProblem{
		Problem:    httpanswer.NewProblem(http.StatusConflict, ErrCodeContactDuplicate, "this mobile number is already held by a "+string(dup.Holder.Kind)),
		HolderKind: string(dup.Holder.Kind), HolderID: dup.Holder.ID,
	})
	return true
}

// handleListUnverifiedContacts pages the supply console's contacts: oldest first by default.
func handleListUnverifiedContacts(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		filter, err := parseContactFilter(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		sort, err := contactsSpec.ParseSortQueryFor(contactsView(filter), q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		if sort.Sort.Key == query.SortContactCallbackAt && len(filter.States) > 0 && !slices.Contains(filter.States, string(unverifiedcontact.StateBusy)) {
			// the callback queue lists the busy contacts: a state filter without busy offers no such queue, the same refusal as a sort the view does not offer
			listFault(w, r, log, &listquery.Error{Code: listquery.CodeSortNotOffered, Detail: "the callback queue lists the busy contacts: state must include busy"})
			return
		}
		cursor, err := pagination.DecodeBound(q.Get("cursor"), query.ContactsCursorBind, sort.Sort.String(), sort.Kind)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		pageSize, ok := parsePageSize(w, r)
		if !ok {
			return
		}
		page, err := a.Queries.ListUnverifiedContacts.Handle(r.Context(), query.ListUnverifiedContactsQuery{
			Sort: sort.Sort, Filter: filter, Cursor: cursor, PageSize: pageSize,
		})
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		out := ListUnverifiedContactsResponse{
			Items: make([]UnverifiedContactDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: sort.Sort.String(), View: contactsView(filter),
		}
		for _, v := range page.Items {
			out.Items = append(out.Items, contactDtoOf(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// parseContactFilter reads the filters of the contacts list; a value the list does not filter by is 400.
func parseContactFilter(q url.Values) (query.ContactFilter, error) {
	s := contactsSpec
	var f query.ContactFilter
	var err error
	if f.States, err = s.Multi(q, "state", func(v string) bool { return unverifiedcontact.State(v).IsValid() }); err != nil {
		return f, err
	}
	if f.CallbackDue, err = s.Flag(q, "callback_due"); err != nil {
		return f, err
	}
	if f.StateGeo, err = s.PrefixQuery(q, "state_geo", 1, 100); err != nil {
		return f, err
	}
	city, err := s.PrefixQuery(q, "city", 1, 100)
	if err != nil {
		return f, err
	}
	f.City = strings.ToLower(city)
	dates, err := s.ParseDateRange(q, "created")
	if err != nil {
		return f, err
	}
	f.From, f.To = istInstants(dates)
	raw, err := s.PrefixQuery(q, "q", 2, 100)
	if err != nil {
		return f, err
	}
	switch n, ok := phone.ParseIndianMobile(raw); {
	case raw == "":
	case ok:
		f.QMobile = n.String()
	default:
		f.QName = strings.ToLower(raw)
	}
	return f, nil
}

func contactDtoOf(v query.UnverifiedContactView) UnverifiedContactDto {
	return UnverifiedContactDto{
		ID: v.ID, State: v.State, ContactName: v.ContactName, MobileE164: v.MobileE164, City: v.City, StateGeo: v.StateGeo,
		CreatedAt: v.CreatedAt.Format(time.RFC3339Nano), CreatedByMembershipID: v.CreatedByMembershipID,
		DoNotContact: v.DoNotContact, CallbackAt: v.CallbackAt, CallbackEndAt: v.CallbackEndAt,
	}
}

func contactDetailDtoOf(d query.ContactDetail) ContactDetailDto {
	dto := ContactDetailDto{
		UnverifiedContactDto: contactDtoOf(d.UnverifiedContactView), RejectionReason: d.RejectionReason, RejectionReasonCode: d.RejectionReasonCode, Publishing: d.Publishing, Email: d.Email, Pincode: d.Pincode,
		District: d.District, Street: d.Street, HasDrugLicence: d.HasDrugLicence, HasGst: d.HasGst, GstNumber: d.GstNumber, HasPan: d.HasPan,
		PanNumber: d.PanNumber, BusinessType: d.BusinessType, MedicineSystem: d.MedicineSystem, ProductRanges: nonNil(d.ProductRanges),
		DosageForms: nonNil(d.DosageForms), OrderValue: d.OrderValue, BuyTimeline: d.BuyTimeline, CallsCount: d.CallsCount, DuplicatesMore: d.DuplicatesMore,
		VerifiedAt: d.VerifiedAt, RejectedAt: d.RejectedAt, Duplicates: make([]ContactHolderDto, 0, len(d.Duplicates)),
		DoNotContactMark: DoNotContactDto{On: d.DoNotContactMark.On, Reason: d.DoNotContactMark.Reason, SetAt: d.DoNotContactMark.SetAt},
	}
	if d.PlatformLeadID != "" {
		dto.PlatformLeadID = &d.PlatformLeadID
	}
	if d.DoNotContactMark.SetByID != "" {
		dto.DoNotContactMark.SetByMembershipID = &d.DoNotContactMark.SetByID
	}
	for _, h := range d.Duplicates {
		dto.Duplicates = append(dto.Duplicates, ContactHolderDto{Kind: string(h.Kind), ID: h.ID, State: h.State, At: h.At})
	}
	return dto
}

// readContact answers 200 with the contact as GET answers it; a failed read is an error the caller maps.
func readContact(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, id string) {
	d, err := a.Queries.GetContactDetail.Handle(r.Context(), unverifiedcontact.ID(id))
	switch {
	case errors.Is(err, query.ErrContactNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeContactNotFound, "")
	case err != nil:
		log.ErrorContext(r.Context(), "read contact failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	default:
		httpanswer.WriteJSON(w, http.StatusOK, contactDetailDtoOf(d))
	}
}

// handleGetContact answers one contact with everything staff see: the whole form, the mark, who else holds the number.
func handleGetContact(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidContactID)
		if !ok {
			return
		}
		readContact(w, r, log, a, id)
	})
}

// handleListContactCalls pages a contact's calls, newest first by default.
func handleListContactCalls(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidContactID)
		if !ok {
			return
		}
		q := r.URL.Query()
		sort, err := contactCallsSpec.ParseSortQuery(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		cursor, err := pagination.DecodeBound(q.Get("cursor"), query.ContactCallsCursorBind(unverifiedcontact.ID(id)), sort.Sort.String(), sort.Kind)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		pageSize, ok := parsePageSize(w, r)
		if !ok {
			return
		}
		page, err := a.Queries.ListContactCalls.Handle(r.Context(), query.ListContactCallsQuery{
			ContactID: unverifiedcontact.ID(id), Sort: sort.Sort, Cursor: cursor, PageSize: pageSize,
		})
		if errors.Is(err, query.ErrContactNotFound) {
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeContactNotFound, "")
			return
		}
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		out := ListContactCallsResponse{Items: make([]VerificationCallDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: sort.Sort.String()}
		for _, c := range page.Items {
			dto := VerificationCallDto{ID: c.ID, Outcome: c.Outcome, Notes: c.Notes, LoggedAt: c.LoggedAt, LoggedByMembershipID: c.LoggedByMembership, ConsentGiven: c.ConsentGiven}
			if c.CallbackStartAt != nil && c.CallbackEndAt != nil {
				dto.CallbackWindow = &CallbackWindowDto{StartAt: *c.CallbackStartAt, EndAt: *c.CallbackEndAt}
			}
			out.Items = append(out.Items, dto)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleEditContact replaces the form of a contact still in the queue and answers the contact as GET does.
func handleEditContact(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidContactID)
		if !ok {
			return
		}
		var req EditUnverifiedContactRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		form, err := formOf(req)
		if err != nil {
			writeLeadFormFault(w, err)
			return
		}
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		err = a.Commands.EditUnverifiedContact.Handle(r.Context(), command.EditUnverifiedContactCommand{
			ContactID: unverifiedcontact.ID(id), Form: form, EditedBy: unverifiedcontact.MembershipID(membershipID),
		})
		if err != nil {
			contactFault(w, r, log, "edit contact", err, ErrCodeInvalidLeadForm)
			return
		}
		readContact(w, r, log, a, id)
	})
}

// handleSetDoNotContact turns the do-not-contact mark on or off and answers the contact as GET does.
func handleSetDoNotContact(log *slog.Logger, a app.Application, on bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidContactID)
		if !ok {
			return
		}
		var req DoNotContactRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		err := a.Commands.SetDoNotContact.Handle(r.Context(), command.SetDoNotContactCommand{
			ContactID: unverifiedcontact.ID(id), On: on, Reason: req.Reason, By: unverifiedcontact.MembershipID(membershipID),
		})
		switch {
		case errors.Is(err, unverifiedcontact.ErrInvalid):
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeInvalidBody, map[string][]string{"reason": {"a reason of 1 to 500 characters is required"}})
		case err != nil:
			contactFault(w, r, log, "set do not contact", err, ErrCodeInvalidBody)
		default:
			readContact(w, r, log, a, id)
		}
	})
}

// contactsView is the view a request reads by its `q`: a name search is answered in name order, a number search in created order.
func contactsView(f query.ContactFilter) string {
	switch {
	case f.QName != "":
		return contactsNameView
	case f.QMobile != "":
		return contactsNumberView
	}
	return contactsBrowseView
}
