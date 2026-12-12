package command

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ----- ChangeLeadStage ------------------------------------------------------

// ChangeLeadStageCommand carries a stage-advance request. The state
// machine in crmlead/stage.go enforces the allowed transitions; the
// handler maps domain errors to the typed [ErrLeadNotFound] /
// [ErrLeadTerminal] / generic invalid sentinels.
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062 —
// flows through as an explicit value, not via ctx-tenancy).
type ChangeLeadStageCommand struct {
	TenantID              tenant.ID
	LeadID                crmlead.ID
	NewStage              crmlead.Stage
	ChangedByMembershipID string
	Reason                string
	// OnlyAssignedTo, when set, limits the command to a lead assigned to this
	// membership: any other lead does not exist for the caller (ErrLeadNotFound).
	// A team scope (ADR 0075) lists several memberships. nil means unrestricted
	// (read_all callers, operators, system callers).
	OnlyAssignedTo []string
}

// ChangeLeadStageHandler runs the stage-advance flow.
type ChangeLeadStageHandler struct {
	leads crmlead.Repository
	now   func() time.Time
}

// NewChangeLeadStageHandler wires the handler. `now` is the injected
// wall-clock (Pure Domain canon — ADR 0047); nil → time.Now.
func NewChangeLeadStageHandler(leads crmlead.Repository, now func() time.Time) ChangeLeadStageHandler {
	if leads == nil {
		panic("command: NewChangeLeadStageHandler leads repository required")
	}
	if now == nil {
		panic("command: NewChangeLeadStageHandler now required")
	}
	return ChangeLeadStageHandler{leads: leads, now: now}
}

// Handle advances the stage. Returns [ErrLeadNotFound] / [ErrLeadTerminal]
// / [crmlead.ErrInvalid] on the respective failures.
func (h ChangeLeadStageHandler) Handle(ctx context.Context, cmd ChangeLeadStageCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("crm change_stage: tenant id required")
	}
	if cmd.LeadID.IsZero() {
		return errors.New("crm change_stage: lead id required")
	}
	if cmd.ChangedByMembershipID == "" {
		return errors.New("crm change_stage: changed-by membership id required")
	}
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, cmd.OnlyAssignedTo) {
			return false, crmlead.ErrNotFound
		}
		oldStage := l.Stage()
		if err := l.ChangeStage(cmd.NewStage, cmd.ChangedByMembershipID, cmd.Reason, now); err != nil {
			return false, err
		}
		// no-op transitions (same stage) → no persist needed.
		if l.Stage() == oldStage {
			return false, nil
		}
		return true, nil
	})
	return mapLeadError(err)
}

// ----- ChangeLeadTemperature -----------------------------------------------

// ChangeLeadTemperatureCommand carries a temperature-update request.
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062).
type ChangeLeadTemperatureCommand struct {
	TenantID              tenant.ID
	LeadID                crmlead.ID
	NewTemperature        crmlead.Temperature
	ChangedByMembershipID string
	// OnlyAssignedTo, when set, limits the command to a lead assigned to this
	// membership: any other lead does not exist for the caller (ErrLeadNotFound).
	// A team scope (ADR 0075) lists several memberships. nil means unrestricted
	// (read_all callers, operators, system callers).
	OnlyAssignedTo []string
}

// ChangeLeadTemperatureHandler runs the temperature-change flow.
type ChangeLeadTemperatureHandler struct {
	leads crmlead.Repository
	now   func() time.Time
}

// NewChangeLeadTemperatureHandler wires the handler. `now` is the
// injected wall-clock (Pure Domain canon — ADR 0047); nil → time.Now.
func NewChangeLeadTemperatureHandler(leads crmlead.Repository, now func() time.Time) ChangeLeadTemperatureHandler {
	if leads == nil {
		panic("command: NewChangeLeadTemperatureHandler leads repository required")
	}
	if now == nil {
		panic("command: NewChangeLeadTemperatureHandler now required")
	}
	return ChangeLeadTemperatureHandler{leads: leads, now: now}
}

// Handle changes the temperature axis.
func (h ChangeLeadTemperatureHandler) Handle(ctx context.Context, cmd ChangeLeadTemperatureCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("crm change_temperature: tenant id required")
	}
	if cmd.LeadID.IsZero() {
		return errors.New("crm change_temperature: lead id required")
	}
	if cmd.ChangedByMembershipID == "" {
		return errors.New("crm change_temperature: changed-by membership id required")
	}
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, cmd.OnlyAssignedTo) {
			return false, crmlead.ErrNotFound
		}
		oldTemp := l.Temperature()
		if err := l.ChangeTemperature(cmd.NewTemperature, cmd.ChangedByMembershipID, now); err != nil {
			return false, err
		}
		if l.Temperature() == oldTemp {
			return false, nil
		}
		return true, nil
	})
	return mapLeadError(err)
}

// ----- ConvertLead ---------------------------------------------------------

// ConvertLeadCommand is the terminal-success transition request.
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062).
type ConvertLeadCommand struct {
	TenantID                tenant.ID
	LeadID                  crmlead.ID
	ConvertedByMembershipID string
	// OnlyAssignedTo, when set, limits the command to a lead assigned to this
	// membership: any other lead does not exist for the caller (ErrLeadNotFound).
	// A team scope (ADR 0075) lists several memberships. nil means unrestricted
	// (read_all callers, operators, system callers).
	OnlyAssignedTo []string
}

// ConvertLeadHandler runs the convert flow.
type ConvertLeadHandler struct {
	leads crmlead.Repository
	now   func() time.Time
}

// NewConvertLeadHandler wires the handler. `now` is the injected
// wall-clock (Pure Domain canon — ADR 0047); nil → time.Now.
func NewConvertLeadHandler(leads crmlead.Repository, now func() time.Time) ConvertLeadHandler {
	if leads == nil {
		panic("command: NewConvertLeadHandler leads repository required")
	}
	if now == nil {
		panic("command: NewConvertLeadHandler now required")
	}
	return ConvertLeadHandler{leads: leads, now: now}
}

// Handle terminally converts the lead.
func (h ConvertLeadHandler) Handle(ctx context.Context, cmd ConvertLeadCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("crm convert: tenant id required")
	}
	if cmd.LeadID.IsZero() {
		return errors.New("crm convert: lead id required")
	}
	if cmd.ConvertedByMembershipID == "" {
		return errors.New("crm convert: converted-by membership id required")
	}
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, cmd.OnlyAssignedTo) {
			return false, crmlead.ErrNotFound
		}
		if err := l.Convert(cmd.ConvertedByMembershipID, now); err != nil {
			return false, err
		}
		return true, nil
	})
	return mapLeadError(err)
}

// ----- LoseLead ------------------------------------------------------------

// LoseLeadCommand is the terminal-failure transition request.
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062).
type LoseLeadCommand struct {
	TenantID           tenant.ID
	LeadID             crmlead.ID
	LostByMembershipID string
	Reason             string
	// OnlyAssignedTo, when set, limits the command to a lead assigned to this
	// membership: any other lead does not exist for the caller (ErrLeadNotFound).
	// A team scope (ADR 0075) lists several memberships. nil means unrestricted
	// (read_all callers, operators, system callers).
	OnlyAssignedTo []string
}

// LoseLeadHandler runs the lose flow.
type LoseLeadHandler struct {
	leads crmlead.Repository
	now   func() time.Time
}

// NewLoseLeadHandler wires the handler. `now` is the injected
// wall-clock (Pure Domain canon — ADR 0047); nil → time.Now.
func NewLoseLeadHandler(leads crmlead.Repository, now func() time.Time) LoseLeadHandler {
	if leads == nil {
		panic("command: NewLoseLeadHandler leads repository required")
	}
	if now == nil {
		panic("command: NewLoseLeadHandler now required")
	}
	return LoseLeadHandler{leads: leads, now: now}
}

// Handle terminally loses the lead. Reason is required per audit
// doctrine.
func (h LoseLeadHandler) Handle(ctx context.Context, cmd LoseLeadCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("crm lose: tenant id required")
	}
	if cmd.LeadID.IsZero() {
		return errors.New("crm lose: lead id required")
	}
	if cmd.LostByMembershipID == "" {
		return errors.New("crm lose: lost-by membership id required")
	}
	if cmd.Reason == "" {
		return errors.New("crm lose: reason required")
	}
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, cmd.OnlyAssignedTo) {
			return false, crmlead.ErrNotFound
		}
		if err := l.Lose(cmd.LostByMembershipID, cmd.Reason, now); err != nil {
			return false, err
		}
		return true, nil
	})
	return mapLeadError(err)
}

// mapLeadError collapses the common domain errors to the app-layer
// sentinels HTTP handlers branch on.
// leadInScope is the one in-command form of the single-lead access rule: a
// command that carries OnlyAssignedTo reaches only a lead assigned to that
// membership in the list. nil is unrestricted.
func leadInScope(l *crmlead.CrmLead, onlyAssignedTo []string) bool {
	return onlyAssignedTo == nil || slices.Contains(onlyAssignedTo, l.AssigneeMembershipID())
}

func mapLeadError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, crmlead.ErrNotFound):
		return ErrLeadNotFound
	case errors.Is(err, crmlead.ErrTerminal):
		return ErrLeadTerminal
	default:
		return err
	}
}
