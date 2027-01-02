package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry"
)

// The public form routes take no token: the key in the path is all a stranger holds. Every unknown or retired key
// gets the same 404.

func publicFormHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
}

func formNotFound(w http.ResponseWriter) {
	httpanswer.WriteProblem(w, http.StatusNotFound, errCodeWebFormNotFound, "")
}

// handleGetWebForm is GET /api/v1/crm/web-forms/{formKey}.
func handleGetWebForm(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		publicFormHeaders(w)
		title, err := a.Queries.GetWebForm.Handle(r.Context(), r.PathValue("formKey"))
		switch {
		case errors.Is(err, leadsettings.ErrNotFound):
			formNotFound(w)
		case err != nil:
			internalError(w, r, log, "get web form", err)
		default:
			httpanswer.WriteJSON(w, http.StatusOK, WebFormDto{Title: title})
		}
	})
}

// handleSubmitWebEnquiry is POST /api/v1/crm/web-forms/{formKey}/enquiries: 204 whether or not the phone was held.
func handleSubmitWebEnquiry(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		publicFormHeaders(w)
		var req WebEnquiryRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		err := a.Commands.SubmitWebEnquiry.Handle(r.Context(), command.SubmitWebEnquiryCommand{
			FormKey: r.PathValue("formKey"),
			Submission: webenquiry.Submission{
				Name: req.ContactName, Phone: req.Phone, City: req.City, Pincode: req.Pincode, Message: req.Message, Consent: req.Consent,
			},
		})
		switch {
		case errors.Is(err, leadsettings.ErrNotFound):
			formNotFound(w)
		case httpanswer.WriteInputRefusal(w, err):
		case err != nil:
			internalError(w, r, log, "submit web enquiry", err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
}

// handleListWebEnquiries is GET /api/v1/crm/web-enquiries, newest first.
func handleListWebEnquiries(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOr401(w, r)
		if !ok {
			return
		}
		cursor, pageSize, ok := pageRequest(w, r, pagination.ListCrmWebEnquiries, tid)
		if !ok {
			return
		}
		page, err := a.Queries.ListWebEnquiries.Handle(r.Context(), query.ListWebEnquiriesQuery{TenantID: tid, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			internalError(w, r, log, "list web enquiries", err)
			return
		}
		out := ListWebEnquiriesResponse{Items: make([]WebEnquiryDto, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for i, v := range page.Items {
			out.Items[i] = WebEnquiryDto{
				ID: v.ID, LeadID: v.LeadID, ContactName: v.Name, Phone: v.Phone, City: v.City, Pincode: v.Pincode,
				Message: v.Message, ExistingLead: v.ExistingLead, ReceivedAt: v.ReceivedAt,
			}
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
