package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// CreateCampaignCommand starts a campaign.
type CreateCampaignCommand struct {
	TenantID tenancy.ID
	Name     string
	By       string
}

// CreateCampaignHandler starts campaigns.
type CreateCampaignHandler struct {
	campaigns campaign.Repository
	now       func() time.Time
	newID     func() campaign.ID
}

// NewCreateCampaignHandler wires the handler.
func NewCreateCampaignHandler(campaigns campaign.Repository, now func() time.Time, newID func() campaign.ID) CreateCampaignHandler {
	if campaigns == nil || now == nil || newID == nil {
		panic("command: NewCreateCampaignHandler all dependencies required")
	}
	return CreateCampaignHandler{campaigns: campaigns, now: now, newID: newID}
}

// Handle stores the campaign and returns its id.
func (h CreateCampaignHandler) Handle(ctx context.Context, cmd CreateCampaignCommand) (campaign.ID, error) {
	c, err := campaign.New(h.newID(), cmd.TenantID, cmd.Name, cmd.By, h.now())
	if err != nil {
		return "", err
	}
	if err := h.campaigns.Add(ctx, c); err != nil {
		return "", fmt.Errorf("create campaign: %w", err)
	}
	return c.ID(), nil
}

// AddCampaignLeadsCommand puts leads on a campaign's list.
type AddCampaignLeadsCommand struct {
	TenantID   tenancy.ID
	CampaignID campaign.ID
	LeadIDs    []crmlead.ID
	By         string
}

// AddCampaignLeadsHandler adds leads to an open campaign, the campaign's row locked so it cannot close meanwhile.
type AddCampaignLeadsHandler struct {
	campaigns campaign.Repository
	uow       pg.TenantUnitOfWork
	now       func() time.Time
}

// NewAddCampaignLeadsHandler wires the handler.
func NewAddCampaignLeadsHandler(campaigns campaign.Repository, uow pg.TenantUnitOfWork, now func() time.Time) AddCampaignLeadsHandler {
	if campaigns == nil || uow == nil || now == nil {
		panic("command: NewAddCampaignLeadsHandler all dependencies required")
	}
	return AddCampaignLeadsHandler{campaigns: campaigns, uow: uow, now: now}
}

// Handle returns how many leads were new to the list; one already on it, or not the company's, is not counted.
func (h AddCampaignLeadsHandler) Handle(ctx context.Context, cmd AddCampaignLeadsCommand) (int, error) {
	if n := len(cmd.LeadIDs); n == 0 || n > campaign.MaxLeadsPerAdd {
		return 0, fieldcheck.Invalid(campaign.ErrInvalid, "lead_ids", "out_of_range", "name 1 to %d leads", campaign.MaxLeadsPerAdd)
	}
	added := 0
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID, func(ctx context.Context) error {
		err := h.campaigns.UpdateByID(ctx, cmd.TenantID, cmd.CampaignID, func(c *campaign.Campaign) (bool, error) {
			return false, c.CanTake()
		})
		if err != nil {
			return err
		}
		added, err = h.campaigns.AddMany(ctx, cmd.TenantID, cmd.CampaignID, cmd.LeadIDs, cmd.By, h.now())
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("add campaign leads: %w", err)
	}
	return added, nil
}

// CloseCampaignCommand ends a campaign.
type CloseCampaignCommand struct {
	TenantID   tenancy.ID
	CampaignID campaign.ID
}

// CloseCampaignHandler ends campaigns; closing a closed one changes nothing.
type CloseCampaignHandler struct {
	campaigns campaign.Repository
	now       func() time.Time
}

// NewCloseCampaignHandler wires the handler.
func NewCloseCampaignHandler(campaigns campaign.Repository, now func() time.Time) CloseCampaignHandler {
	if campaigns == nil || now == nil {
		panic("command: NewCloseCampaignHandler all dependencies required")
	}
	return CloseCampaignHandler{campaigns: campaigns, now: now}
}

// Handle closes the campaign.
func (h CloseCampaignHandler) Handle(ctx context.Context, cmd CloseCampaignCommand) error {
	err := h.campaigns.UpdateByID(ctx, cmd.TenantID, cmd.CampaignID, func(c *campaign.Campaign) (bool, error) {
		return c.Close(h.now()), nil
	})
	if err != nil {
		return fmt.Errorf("close campaign: %w", err)
	}
	return nil
}
