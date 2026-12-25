package bridges

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// LeadHistory answers CRM's record history from Identity's company audit feed.
type LeadHistory struct {
	Feed identityquery.ListAuditEventsByTenantHandler
}

// leadHistoryKeys is what a history row says about its request. The rest of the payload can name
// other records (a bulk request lists every lead it touched), which the caller may not see.
var leadHistoryKeys = []string{"method", "route", "code", "stage", "suppressed"}

// ForLead implements [crmquery.LeadHistoryReader].
func (h LeadHistory) ForLead(ctx context.Context, tenantID tenancy.ID, ids []crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[crmquery.LeadHistoryEvent], error) {
	records := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		record, err := uuid.Parse(id.String())
		if err != nil {
			return pagination.Page[crmquery.LeadHistoryEvent]{}, fmt.Errorf("lead history: lead id: %w", err)
		}
		records[i] = record
	}
	page, err := h.Feed.Handle(ctx, identityquery.ListAuditEventsByTenantQuery{
		TenantID: tenantID, Cursor: cursor, PageSize: pageSize, RecordIDs: records,
	})
	if err != nil {
		return pagination.Page[crmquery.LeadHistoryEvent]{}, fmt.Errorf("lead history: %w", err)
	}
	out := pagination.Page[crmquery.LeadHistoryEvent]{
		Items: make([]crmquery.LeadHistoryEvent, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor,
	}
	for _, v := range page.Items {
		payload, err := leadHistoryPayload(v.PayloadRaw)
		if err != nil {
			return pagination.Page[crmquery.LeadHistoryEvent]{}, fmt.Errorf("lead history: payload of %s: %w", v.ID, err)
		}
		out.Items = append(out.Items, crmquery.LeadHistoryEvent{
			ID: v.ID, Action: v.Action, ActorMembershipID: v.ActorMembershipID, ActorName: v.ActorName, BySupport: v.BySupport,
			CorrelationID: v.CorrelationID, OccurredAt: v.OccurredAt, DurationMs: v.DurationMs, Succeeded: v.Succeeded, Payload: payload,
		})
	}
	return out, nil
}

func leadHistoryPayload(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	kept := map[string]json.RawMessage{}
	for _, k := range leadHistoryKeys {
		if v, ok := all[k]; ok {
			kept[k] = v
		}
	}
	return json.Marshal(kept)
}
