package campaign_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
)

var now = time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

func newCampaign(name string) (*campaign.Campaign, error) {
	return campaign.New(campaign.ID(uuid.NewString()), tenancy.ID(uuid.NewString()), name, uuid.NewString(), now)
}

func TestNewNeedsAName(t *testing.T) {
	t.Parallel()
	c, err := newCampaign("  Diwali offer ")
	if err != nil || c.Name() != "Diwali offer" {
		t.Fatalf("%v", err)
	}
	for _, name := range []string{" ", strings.Repeat("a", campaign.MaxNameChars+1)} {
		if _, err := newCampaign(name); !errors.Is(err, campaign.ErrInvalid) {
			t.Errorf("%q: err = %v", name, err)
		}
	}
}

func TestAClosedCampaignTakesNoLeadsAndKeepsItsClosingTime(t *testing.T) {
	t.Parallel()
	c, err := newCampaign("x")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CanTake(); err != nil {
		t.Fatal(err)
	}
	if !c.Close(now) || c.Close(now.Add(time.Hour)) || !c.ClosedAt().Equal(now) {
		t.Fatalf("closed at %v", c.ClosedAt())
	}
	if err := c.CanTake(); !errors.Is(err, campaign.ErrClosed) {
		t.Fatalf("err = %v", err)
	}
}
