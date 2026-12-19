package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

func handleListDrugLicences(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := parseTenantIDPath(w, r)
		if !ok {
			return
		}
		items, err := drugLicences(r.Context(), a, tid)
		if err != nil {
			writeDrugLicenceError(w, log, r, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, DrugLicenceListResponse{Items: items, HasMore: false}) // the whole list: at most companylicence.MaxPerCompany
	})
}

func handleAddDrugLicence(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := parseTenantIDPath(w, r)
		if !ok {
			return
		}
		var req AddDrugLicenceRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		fields, err := licenceFields(req.Forms, req.Number, req.IssuingStateCode, req.ValidFrom, req.ValidTo)
		if err != nil {
			writeDrugLicenceError(w, log, r, err)
			return
		}
		id, err := a.Commands.AddDrugLicence.Handle(r.Context(), command.AddDrugLicenceCommand{
			TenantID: tid, Fields: fields, By: licenceAuthor(r.Context()),
		})
		if err != nil {
			writeDrugLicenceError(w, log, r, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedDrugLicenceResponse{ID: id.String()})
	})
}

func handleEditDrugLicence(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, ok := licencePath(w, r, log)
		if !ok {
			return
		}
		var req EditDrugLicenceRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		fields, err := licenceFields(req.Forms, req.Number, req.IssuingStateCode, req.ValidFrom, req.ValidTo)
		if err == nil {
			err = a.Commands.EditDrugLicence.Handle(r.Context(), command.EditDrugLicenceCommand{
				TenantID: tid, LicenceID: id, ExpectedVersion: req.ExpectedVersion, Fields: fields,
			})
		}
		answerDrugLicence(w, log, r, a, tid, id, err)
	})
}

func handleSetDrugLicenceActive(log *slog.Logger, a app.Application, active bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, ok := licencePath(w, r, log)
		if !ok {
			return
		}
		err := a.Commands.SetDrugLicenceActive.Handle(r.Context(), command.SetDrugLicenceActiveCommand{
			TenantID: tid, LicenceID: id, Active: active,
		})
		answerDrugLicence(w, log, r, a, tid, id, err)
	})
}

func licencePath(w http.ResponseWriter, r *http.Request, log *slog.Logger) (tenant.ID, companylicence.ID, bool) {
	tid, ok := parseTenantIDPath(w, r)
	if !ok {
		return "", "", false
	}
	id, err := companylicence.ParseID(r.PathValue("licenceId"))
	if err != nil {
		writeDrugLicenceError(w, log, r, err)
		return "", "", false
	}
	return tid, id, true
}

// answerDrugLicence answers a write with the licence as the list shows it.
func answerDrugLicence(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id companylicence.ID, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[DrugLicenceDto]{
		Log: log, What: "read drug licence after write", Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { writeDrugLicenceError(w, log, r, err) },
		Read: func(ctx context.Context) (DrugLicenceDto, error) {
			items, err := drugLicences(ctx, a, tid)
			if err != nil {
				return DrugLicenceDto{}, err
			}
			i := slices.IndexFunc(items, func(d DrugLicenceDto) bool { return d.ID == id.String() })
			if i < 0 {
				return DrugLicenceDto{}, companylicence.ErrNotFound
			}
			return items[i], nil
		},
		WriteJSON: httpanswer.WriteJSON,
	})
}

func drugLicences(ctx context.Context, a app.Application, tid tenant.ID) ([]DrugLicenceDto, error) {
	views, err := a.Queries.CompanyLicences.Handle(ctx, query.CompanyLicencesQuery{TenantID: tid})
	if err != nil {
		return nil, err
	}
	items := make([]DrugLicenceDto, len(views))
	for i, v := range views {
		items[i] = DrugLicenceDto(v)
	}
	return items, nil
}

// licenceFields parses the dates of a licence body. An absent date is left zero for the aggregate
// to refuse as required; a malformed one is refused here.
func licenceFields(forms []string, number, stateCode, validFrom, validTo string) (companylicence.Fields, error) {
	f := companylicence.Fields{Forms: forms, Number: number, IssuingStateCode: stateCode}
	if validFrom != "" {
		d, err := licenceDate("valid_from", validFrom)
		if err != nil {
			return f, err
		}
		f.ValidFrom = d
	}
	if validTo != "" {
		d, err := licenceDate("valid_to", validTo)
		if err != nil {
			return f, err
		}
		f.ValidTo = &d
	}
	return f, nil
}

func licenceDate(field, raw string) (time.Time, error) {
	d, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		return time.Time{}, fieldcheck.Invalid(companylicence.ErrInvalid, field, "invalid_date", "%s is not a YYYY-MM-DD date", field)
	}
	return d, nil
}

// licenceAuthor is who recorded the licence: the member acting in the company, or the LeadKart
// person behind the call.
func licenceAuthor(ctx context.Context) companylicence.Author {
	actor, _ := authn.ImportActor(ctx)
	if actor.MembershipID != uuid.Nil {
		return companylicence.Author{MembershipID: membership.ID(actor.MembershipID.String())}
	}
	return companylicence.Author{OperatorPersonID: actor.OperatorPersonID.String()}
}

func writeDrugLicenceError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case errors.Is(err, companylicence.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeDrugLicenceNotFound, "")
	case errors.Is(err, companylicence.ErrDuplicate):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDrugLicenceDuplicate, "a licence with this number is already recorded")
	case errors.Is(err, companylicence.ErrVersionConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDrugLicenceVersionConflict, "the licence changed since it was read")
	case errors.Is(err, companylicence.ErrLimit):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeDrugLicenceLimit, "the company already keeps the most licences it can")
	case httpanswer.WriteInputRefusal(w, err):
	default:
		log.ErrorContext(r.Context(), "drug licence request failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}
