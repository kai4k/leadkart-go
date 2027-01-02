package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
)

// CampaignResults is what became of a campaign's leads since each was added.
type CampaignResults struct {
	Targets, Called, Converted, Lost int
}

// CampaignLead is one lead of a campaign.
type CampaignLead struct {
	LeadID  string
	Name    string
	Phone   string
	City    string
	Stage   string
	AddedAt time.Time
	Called  bool
	// MemberLeadID is the lead that was added, when a merge has since moved it into LeadID; it orders the page.
	MemberLeadID string
}

// CampaignReader reads what a campaign's leads have done.
type CampaignReader interface {
	Results(ctx context.Context, tenantID tenancy.ID, id campaign.ID) (CampaignResults, error)
	LeadsPage(ctx context.Context, tenantID tenancy.ID, id campaign.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[CampaignLead], error)
}

// CampaignView is a campaign; a zero ClosedAt is one still open.
type CampaignView struct {
	ID        string
	Name      string
	CreatedBy string
	CreatedAt time.Time
	ClosedAt  time.Time
}

// CampaignDetail is a campaign and what came of it.
type CampaignDetail struct {
	CampaignView
	Results CampaignResults
}

func projectCampaign(c *campaign.Campaign) CampaignView {
	return CampaignView{ID: string(c.ID()), Name: c.Name(), CreatedBy: c.CreatedByMembershipID(), CreatedAt: c.CreatedAt(), ClosedAt: c.ClosedAt()}
}

// CampaignLoader loads and pages campaigns.
type CampaignLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id campaign.ID) (*campaign.Campaign, error)
	ListPage(ctx context.Context, tenantID tenancy.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*campaign.Campaign], error)
}

// Campaigns are the reads of a company's campaigns. An unknown campaign is campaign.ErrNotFound.
type Campaigns struct {
	campaigns CampaignLoader
	reader    CampaignReader
}

// NewCampaigns wires the reads.
func NewCampaigns(campaigns CampaignLoader, reader CampaignReader) Campaigns {
	if campaigns == nil || reader == nil {
		panic("query: NewCampaigns all dependencies required")
	}
	return Campaigns{campaigns: campaigns, reader: reader}
}

// Get is one campaign with its results.
func (h Campaigns) Get(ctx context.Context, tid tenancy.ID, id campaign.ID) (CampaignDetail, error) {
	c, err := h.campaigns.GetByID(ctx, tid, id)
	if err != nil {
		return CampaignDetail{}, fmt.Errorf("get campaign: %w", err)
	}
	results, err := h.reader.Results(ctx, tid, id)
	if err != nil {
		return CampaignDetail{}, fmt.Errorf("get campaign: %w", err)
	}
	return CampaignDetail{CampaignView: projectCampaign(c), Results: results}, nil
}

// List is one page of the campaigns, newest first.
func (h Campaigns) List(ctx context.Context, tid tenancy.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[CampaignView], error) {
	page, err := h.campaigns.ListPage(ctx, tid, cursor, pageSize)
	if err != nil {
		return pagination.Page[CampaignView]{}, fmt.Errorf("list campaigns: %w", err)
	}
	items := make([]CampaignView, len(page.Items))
	for i, c := range page.Items {
		items[i] = projectCampaign(c)
	}
	return pagination.Page[CampaignView]{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}

// Leads is one page of a campaign's leads.
func (h Campaigns) Leads(ctx context.Context, tid tenancy.ID, id campaign.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[CampaignLead], error) {
	if _, err := h.campaigns.GetByID(ctx, tid, id); err != nil {
		return pagination.Page[CampaignLead]{}, fmt.Errorf("list campaign leads: %w", err)
	}
	return h.reader.LeadsPage(ctx, tid, id, cursor, pageSize)
}
