// Package command holds companysettings CQRS command handlers.
//
// Each handler is a concrete struct with a single Handle method; handlers
// aggregate as fields on the [app.Application] facade. Boundary discipline
// (ADR 0047): handlers depend on the domain repository INTERFACE only.
package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/commercesettings"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ChangeSettingsCommand is one PATCH of the commerce policy.
type ChangeSettingsCommand struct {
	TenantID tenant.ID
	// ExpectedVersion is the version the caller form was loaded at.
	ExpectedVersion int64
	Changes         commercepolicy.Changes
	Reason          string

	ActorMembershipID      membership.ID
	ImpersonatorOperatorID string
	// MayManage and MayManageTax are the caller permissions, decided by the
	// route; the aggregate enforces them per changed key.
	MayManage    bool
	MayManageTax bool
}

// SettingsResult is the policy after a command: the response IS the refetch
// (ADR 0074), so a caller never reads again to learn the new version.
type SettingsResult struct {
	Version   int64
	Policy    commercepolicy.Policy
	UpdatedAt time.Time
	UpdatedBy membership.ID
	// Changed is false when the request matched the current policy and the
	// version did not move.
	Changed bool
}

// ChangeSettingsHandler applies a patch under the tenant's policy row lock.
type ChangeSettingsHandler struct {
	settings commercesettings.Repository
	usage    ScheduleUsageReader
	series   NumberSeriesReader
	now      func() time.Time
}

// NewChangeSettingsHandler wires the handler.
func NewChangeSettingsHandler(settings commercesettings.Repository, usage ScheduleUsageReader, series NumberSeriesReader, now func() time.Time) ChangeSettingsHandler {
	if settings == nil || usage == nil || series == nil {
		panic("command: NewChangeSettingsHandler settings, usage and series required")
	}
	if now == nil {
		panic("command: NewChangeSettingsHandler now required")
	}
	return ChangeSettingsHandler{settings: settings, usage: usage, series: series, now: now}
}

// Handle runs the change. A stale ExpectedVersion is
// [commercesettings.ErrVersionConflict]; a refused value is a
// commercepolicy.FieldErrors error (see commercepolicy.Fields).
func (h ChangeSettingsHandler) Handle(ctx context.Context, cmd ChangeSettingsCommand) (SettingsResult, error) {
	if cmd.TenantID == "" {
		return SettingsResult{}, errors.New("change company settings: tenant id required")
	}
	// Whether any product carries a schedule class is Inventory's fact; it is read
	// BEFORE the policy row is locked (a second connection under the lock is the
	// pool-deadlock shape) and only when the patch turns the schedule mode off.
	var scheduled int64
	if turnsScheduleOff(cmd.Changes) {
		n, err := h.usage.ProductsWithSchedule(ctx, cmd.TenantID)
		if err != nil {
			return SettingsResult{}, fmt.Errorf("change company settings: read schedule usage: %w", err)
		}
		scheduled = n
	}
	// What the number series printed this year is Orders' fact, read the same way and only when the
	// patch names a document prefix. A number taken between this read and the commit is judged when
	// it is taken: a series with no room left is refused there (409 number_series_full).
	var series commercepolicy.IssuedSeries
	if changesDocPrefix(cmd.Changes) {
		s, err := h.series.SeriesThisYear(ctx, cmd.TenantID)
		if err != nil {
			return SettingsResult{}, fmt.Errorf("change company settings: read number series: %w", err)
		}
		series = s
	}
	var out SettingsResult
	err := h.settings.UpdateByID(ctx, cmd.TenantID, func(s *commercesettings.Settings) (bool, error) {
		res, err := s.Change(commercesettings.ChangeInput{
			ExpectedVersion: cmd.ExpectedVersion, Changes: cmd.Changes, Reason: cmd.Reason,
			Actor:     commercesettings.Actor{MembershipID: cmd.ActorMembershipID, ImpersonatorOperatorID: cmd.ImpersonatorOperatorID},
			MayManage: cmd.MayManage, MayManageTax: cmd.MayManageTax, ScheduledProducts: scheduled,
			Series: series, Now: h.now(),
		})
		if err != nil {
			return false, err
		}
		out = resultOf(s, res.Changed)
		return res.Changed, nil
	})
	if err != nil {
		return SettingsResult{}, fmt.Errorf("change company settings: %w", err)
	}
	return out, nil
}

// turnsScheduleOff reports whether the patch sets drug_schedule.mode to off.
func turnsScheduleOff(changes commercepolicy.Changes) bool {
	raw, ok := changes["drug_schedule.mode"]
	if !ok {
		return false
	}
	var v string
	return json.Unmarshal(raw, &v) == nil && v == commercepolicy.DrugScheduleOff
}

func resultOf(s *commercesettings.Settings, changed bool) SettingsResult {
	return SettingsResult{Version: s.Version(), Policy: s.Policy(), UpdatedAt: s.UpdatedAt(), UpdatedBy: s.UpdatedBy(), Changed: changed}
}
