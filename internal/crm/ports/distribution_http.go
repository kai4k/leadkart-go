package ports

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// DistributionRuleDto is one rule of a company's distribution rules. The rotation position of a rule is never on the wire.
type DistributionRuleDto struct {
	Kind            string   `json:"kind"`
	PincodePrefixes []string `json:"pincode_prefixes"`
	Districts       []string `json:"districts"`
	// States are GST state codes ("27").
	States  []string `json:"states"`
	Members []string `json:"members"`
}

// DistributionRulesDto is a company's distribution rules as the GET and the PUT answer.
type DistributionRulesDto struct {
	Rules                 []DistributionRuleDto `json:"rules"`
	CapOpenLeads          *int                  `json:"cap_open_leads"`
	FallbackMembershipID  *string               `json:"fallback_membership_id"`
	FirstCallHours        *int                  `json:"first_call_hours"`
	UpdatedAt             *time.Time            `json:"updated_at"`
	UpdatedByMembershipID *string               `json:"updated_by_membership_id"`
	Version               int64                 `json:"version"`
}

// SetDistributionRulesRequest is the PUT body: the whole rule set and why.
type SetDistributionRulesRequest struct {
	Rules                []DistributionRuleDto `json:"rules"`
	CapOpenLeads         *int                  `json:"cap_open_leads"`
	FallbackMembershipID *string               `json:"fallback_membership_id"`
	FirstCallHours       *int                  `json:"first_call_hours"`
	Reason               string                `json:"reason"`
}

func (q SetDistributionRulesRequest) input() distribution.Input {
	in := distribution.Input{CapOpenLeads: q.CapOpenLeads, FirstCallHours: q.FirstCallHours}
	if q.FallbackMembershipID != nil {
		in.FallbackMembershipID = *q.FallbackMembershipID
	}
	in.Rules = make([]distribution.RuleInput, 0, len(q.Rules))
	for _, r := range q.Rules {
		in.Rules = append(in.Rules, distribution.RuleInput{
			Kind:    distribution.Kind(r.Kind),
			Match:   distribution.Match{PincodePrefixes: r.PincodePrefixes, Districts: r.Districts, States: r.States},
			Members: r.Members,
		})
	}
	return in
}

func distributionRulesDto(v query.DistributionRulesView) DistributionRulesDto {
	out := DistributionRulesDto{Rules: make([]DistributionRuleDto, 0, len(v.Rules)), CapOpenLeads: v.CapOpenLeads, FirstCallHours: v.FirstCallHours, Version: v.Version}
	for _, r := range v.Rules {
		out.Rules = append(out.Rules, DistributionRuleDto{Kind: r.Kind, PincodePrefixes: r.PincodePrefixes, Districts: r.Districts, States: r.States, Members: r.Members})
	}
	if v.FallbackMembershipID != "" {
		out.FallbackMembershipID = &v.FallbackMembershipID
	}
	if v.Version > 0 {
		at, by := v.UpdatedAt, v.UpdatedBy
		out.UpdatedAt, out.UpdatedByMembershipID = &at, &by
	}
	return out
}

// handleGetDistributionRules is GET /api/v1/crm/distribution-rules: the company's rules (empty when it never wrote any).
func handleGetDistributionRules(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		v, err := a.Queries.GetDistributionRules.Handle(r.Context(), query.GetDistributionRulesQuery{TenantID: tenant.ID(effTenant)})
		if err != nil {
			log.ErrorContext(r.Context(), "crm: get distribution rules", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, distributionRulesDto(v))
	})
}

// handleSetDistributionRules is PUT /api/v1/crm/distribution-rules: the whole rule set replaces the company's (every rotation starts
// again); it answers the rules as the GET reads them (ADR 0074).
func handleSetDistributionRules(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req SetDistributionRulesRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		tid := tenant.ID(effTenant)
		err := a.Commands.SetDistributionRules.Handle(r.Context(), command.SetDistributionRulesCommand{TenantID: tid, By: c.MembershipID, Input: req.input(), Reason: req.Reason})
		httpanswer.Answer(w, r, httpanswer.Mutation[DistributionRulesDto]{
			Log: log, What: "read distribution rules after write", Status: http.StatusOK, Err: err, WriteJSON: httpanswer.WriteJSON,
			Read: func(ctx context.Context) (DistributionRulesDto, error) {
				v, err := a.Queries.GetDistributionRules.Handle(ctx, query.GetDistributionRulesQuery{TenantID: tid})
				return distributionRulesDto(v), err //nolint:wrapcheck // the loader's own answer
			},
			MapErr: func(w http.ResponseWriter, err error) {
				if httpanswer.WriteInputRefusal(w, err) {
					return
				}
				log.ErrorContext(r.Context(), "crm: set distribution rules", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			},
		})
	})
}
