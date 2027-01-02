package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// pageRequest reads the cursor and page size of a list.
func pageRequest(w http.ResponseWriter, r *http.Request, list string, tid tenancy.ID) (pagination.Cursor, int, bool) {
	params := r.URL.Query()
	cursor, err := pagination.Decode(params.Get("cursor"), pagination.BindTenant(list, tid))
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, err.Error())
		return pagination.Cursor{}, 0, false
	}
	pageSize, ok := httpanswer.PageSize(w, params.Get("page_size"))
	return cursor, pageSize, ok
}

// campaignRequest is the company and campaign a route names; a path that is no id names no campaign.
func campaignRequest(w http.ResponseWriter, r *http.Request) (tenancy.ID, campaign.ID, bool) {
	tid, ok := tenantOr401(w, r)
	if !ok {
		return "", "", false
	}
	id, ok := authn.CanonicalID(r.PathValue("campaignId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeCampaignNotFound, "")
		return "", "", false
	}
	return tid, campaign.ID(id), true
}

// writeCampaignError answers a refused campaign request.
func writeCampaignError(w http.ResponseWriter, r *http.Request, log *slog.Logger, op string, err error) {
	switch {
	case errors.Is(err, campaign.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeCampaignNotFound, "")
	case errors.Is(err, campaign.ErrClosed):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeCampaignClosed, "the campaign is closed and takes no more leads")
	case httpanswer.WriteInputRefusal(w, err):
	default:
		internalError(w, r, log, op, err)
	}
}

func campaignDto(v query.CampaignView) CampaignDto {
	return CampaignDto{ID: v.ID, Name: v.Name, CreatedByMembershipID: v.CreatedBy, CreatedAt: v.CreatedAt, ClosedAt: v.ClosedAt}
}

// handleCreateCampaign is POST /api/v1/crm/campaigns.
func handleCreateCampaign(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOr401(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req CreateCampaignRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		id, err := a.Commands.CreateCampaign.Handle(r.Context(), command.CreateCampaignCommand{TenantID: tid, Name: req.Name, By: c.MembershipID})
		if err != nil {
			writeCampaignError(w, r, log, "create campaign", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreateCampaignResponse{ID: string(id)})
	})
}

// handleListCampaigns is GET /api/v1/crm/campaigns, newest first.
func handleListCampaigns(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOr401(w, r)
		if !ok {
			return
		}
		cursor, pageSize, ok := pageRequest(w, r, pagination.ListCrmCampaigns, tid)
		if !ok {
			return
		}
		page, err := a.Queries.Campaigns.List(r.Context(), tid, cursor, pageSize)
		if err != nil {
			internalError(w, r, log, "list campaigns", err)
			return
		}
		out := ListCampaignsResponse{Items: make([]CampaignDto, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for i, v := range page.Items {
			out.Items[i] = campaignDto(v)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleGetCampaign is GET /api/v1/crm/campaigns/{campaignId}, with its results.
func handleGetCampaign(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, ok := campaignRequest(w, r)
		if !ok {
			return
		}
		v, err := a.Queries.Campaigns.Get(r.Context(), tid, id)
		if err != nil {
			writeCampaignError(w, r, log, "get campaign", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, CampaignDetailDto{CampaignDto: campaignDto(v.CampaignView), Results: CampaignResultsDto(v.Results)})
	})
}

// handleAddCampaignLeads is POST /api/v1/crm/campaigns/{campaignId}/leads.
func handleAddCampaignLeads(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, ok := campaignRequest(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req AddCampaignLeadsRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		leads := make([]crmlead.ID, len(req.LeadIDs))
		for i, raw := range req.LeadIDs {
			leadID, ok := authn.CanonicalID(raw)
			if !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidLeadID, "lead_ids must be UUIDs")
				return
			}
			leads[i] = crmlead.ID(leadID)
		}
		added, err := a.Commands.AddCampaignLeads.Handle(r.Context(), command.AddCampaignLeadsCommand{TenantID: tid, CampaignID: id, LeadIDs: leads, By: c.MembershipID})
		if err != nil {
			writeCampaignError(w, r, log, "add campaign leads", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, AddCampaignLeadsResponse{Added: added})
	})
}

// handleListCampaignLeads is GET /api/v1/crm/campaigns/{campaignId}/leads.
func handleListCampaignLeads(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, ok := campaignRequest(w, r)
		if !ok {
			return
		}
		cursor, pageSize, ok := pageRequest(w, r, pagination.ListCrmCampaignLeads, tid)
		if !ok {
			return
		}
		page, err := a.Queries.Campaigns.Leads(r.Context(), tid, id, cursor, pageSize)
		if err != nil {
			writeCampaignError(w, r, log, "list campaign leads", err)
			return
		}
		out := ListCampaignLeadsResponse{Items: make([]CampaignLeadDto, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for i, v := range page.Items {
			out.Items[i] = CampaignLeadDto{
				LeadID: v.LeadID, ContactName: v.Name, PhoneE164: v.Phone, City: v.City, Stage: v.Stage, AddedAt: v.AddedAt, Called: v.Called,
			}
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleCloseCampaign is POST /api/v1/crm/campaigns/{campaignId}/close.
func handleCloseCampaign(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, ok := campaignRequest(w, r)
		if !ok {
			return
		}
		if err := a.Commands.CloseCampaign.Handle(r.Context(), command.CloseCampaignCommand{TenantID: tid, CampaignID: id}); err != nil {
			writeCampaignError(w, r, log, "close campaign", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
