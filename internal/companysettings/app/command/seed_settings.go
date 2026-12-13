package command

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/commercesettings"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// SeedSettingsCommand stores version 1 (the defaults and the GST 2.0 slabs as active rates) for a
// tenant that has no stored policy. Driven by the tenant-registered subscriber.
type SeedSettingsCommand struct {
	TenantID tenant.ID
}

// SeedSettingsResult says whether the policy already existed (a replay).
type SeedSettingsResult struct {
	AlreadyExisted bool
}

// SeedSettingsHandler seeds the first version. Idempotent: a stored policy is
// left alone and the replay acknowledges.
type SeedSettingsHandler struct {
	settings commercesettings.Repository
	now      func() time.Time
}

// NewSeedSettingsHandler wires the handler.
func NewSeedSettingsHandler(settings commercesettings.Repository, now func() time.Time) SeedSettingsHandler {
	if settings == nil {
		panic("command: NewSeedSettingsHandler settings required")
	}
	if now == nil {
		panic("command: NewSeedSettingsHandler now required")
	}
	return SeedSettingsHandler{settings: settings, now: now}
}

// Handle stores version 1 once; the policy_changed event rides the same
// transaction, so Orders and Inventory learn it like any other version.
func (h SeedSettingsHandler) Handle(ctx context.Context, cmd SeedSettingsCommand) (SeedSettingsResult, error) {
	if cmd.TenantID == "" {
		return SeedSettingsResult{}, errors.New("seed company settings: tenant id required")
	}
	var out SeedSettingsResult
	err := h.settings.UpdateByID(ctx, cmd.TenantID, func(s *commercesettings.Settings) (bool, error) {
		if err := s.Seed(h.now(), statutoryGSTRateIDs(cmd.TenantID)); err != nil {
			if errors.Is(err, commercesettings.ErrAlreadySeeded) {
				out.AlreadyExisted = true
				return false, nil
			}
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return SeedSettingsResult{}, fmt.Errorf("seed company settings: %w", err)
	}
	return out, nil
}

// statutoryGSTRateNamespace is the UUIDv5 namespace of the seeded GST rates' ids. Fixed: a new value
// would give a replayed seed of the same company other ids.
var statutoryGSTRateNamespace = uuid.MustParse("3c1f1f6e-9a54-4b0e-8f0a-2d6f5b7c9e41")

// statutoryGSTRateIDs names the seeded rate of each GST 2.0 slab for tenantID: a UUIDv5 of the company
// and the slab, so the same company's seed always names the same rates.
func statutoryGSTRateIDs(tenantID tenant.ID) map[int]string {
	ids := map[int]string{}
	for _, bps := range commercepolicy.GSTSlabsBps() {
		ids[bps] = uuid.NewSHA1(statutoryGSTRateNamespace, []byte(tenantID.String()+"/"+strconv.Itoa(bps))).String()
	}
	return ids
}
