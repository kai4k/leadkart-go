package command

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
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
	TenantID              tenancy.ID
	LeadID                crmlead.ID
	NewStage              crmlead.Stage
	ChangedByMembershipID string
	Reason                string
	// BatchID is the bulk call making the change; empty for a single change. Its event names the call.
	BatchID string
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
	_, err := h.Change(ctx, cmd)
	return err
}

// Change is [ChangeLeadStageHandler.Handle] that also says whether the lead moved (false: it was already at the
// stage and nothing was written).
func (h ChangeLeadStageHandler) Change(ctx context.Context, cmd ChangeLeadStageCommand) (bool, error) {
	if cmd.TenantID.IsZero() {
		return false, errors.New("crm change_stage: tenant id required")
	}
	if cmd.LeadID.IsZero() {
		return false, errors.New("crm change_stage: lead id required")
	}
	if cmd.ChangedByMembershipID == "" {
		return false, errors.New("crm change_stage: changed-by membership id required")
	}
	now := h.now()
	moved := false
	err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, cmd.OnlyAssignedTo) {
			return false, crmlead.ErrNotFound
		}
		oldStage := l.Stage()
		if err := l.ChangeStageInBatch(cmd.NewStage, cmd.ChangedByMembershipID, cmd.Reason, cmd.BatchID, now); err != nil {
			return false, err
		}
		// no-op transitions (same stage) → no persist needed.
		moved = l.Stage() != oldStage
		return moved, nil
	})
	if err = mapLeadError(err); err != nil {
		return false, err
	}
	return moved, nil
}

// ----- ChangeLeadTemperature -----------------------------------------------

// ChangeLeadTemperatureCommand carries a temperature-update request.
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062).
type ChangeLeadTemperatureCommand struct {
	TenantID              tenancy.ID
	LeadID                crmlead.ID
	NewTemperature        crmlead.Temperature
	ChangedByMembershipID string
	// BatchID is the bulk call making the change; empty for a single change. Its event names the call.
	BatchID string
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
	_, err := h.Change(ctx, cmd)
	return err
}

// Change is [ChangeLeadTemperatureHandler.Handle] that also says whether the temperature moved (false: it was
// already there and nothing was written).
func (h ChangeLeadTemperatureHandler) Change(ctx context.Context, cmd ChangeLeadTemperatureCommand) (bool, error) {
	if cmd.TenantID.IsZero() {
		return false, errors.New("crm change_temperature: tenant id required")
	}
	if cmd.LeadID.IsZero() {
		return false, errors.New("crm change_temperature: lead id required")
	}
	if cmd.ChangedByMembershipID == "" {
		return false, errors.New("crm change_temperature: changed-by membership id required")
	}
	now := h.now()
	moved := false
	err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, cmd.OnlyAssignedTo) {
			return false, crmlead.ErrNotFound
		}
		oldTemp := l.Temperature()
		if err := l.ChangeTemperatureInBatch(cmd.NewTemperature, cmd.ChangedByMembershipID, cmd.BatchID, now); err != nil {
			return false, err
		}
		moved = l.Temperature() != oldTemp
		return moved, nil
	})
	if err = mapLeadError(err); err != nil {
		return false, err
	}
	return moved, nil
}

// ----- ConvertLead ---------------------------------------------------------

// ConvertLeadCommand is the terminal-success transition request.
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062).
type ConvertLeadCommand struct {
	TenantID                tenancy.ID
	LeadID                  crmlead.ID
	ConvertedByMembershipID string
	// BatchID is the bulk call making the change; empty for a single one. Its event names the call.
	BatchID string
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
		if err := l.ConvertInBatch(cmd.ConvertedByMembershipID, cmd.BatchID, now); err != nil {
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
	TenantID           tenancy.ID
	LeadID             crmlead.ID
	LostByMembershipID string
	ReasonCode         crmlead.LostReasonCode
	// Reason is the person's words; required only for [crmlead.LostOther].
	Reason string
	// BatchID is the bulk call making the change; empty for a single one. Its event names the call.
	BatchID string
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

// Handle loses the lead for a coded reason.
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
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, cmd.OnlyAssignedTo) {
			return false, crmlead.ErrNotFound
		}
		if err := l.LoseInBatch(cmd.LostByMembershipID, cmd.ReasonCode, cmd.Reason, cmd.BatchID, now); err != nil {
			return false, err
		}
		return true, nil
	})
	return mapLeadError(err)
}

// ----- ReopenLead ----------------------------------------------------------

// ReopenLeadCommand brings a lost lead back to contacted.
type ReopenLeadCommand struct {
	TenantID               tenancy.ID
	LeadID                 crmlead.ID
	ReopenedByMembershipID string
	// OnlyAssignedTo is the caller's lead scope, as in [LoseLeadCommand].
	OnlyAssignedTo []string
}

// ReopenLeadHandler runs the reopen flow.
type ReopenLeadHandler struct {
	leads crmlead.Repository
	now   func() time.Time
}

// NewReopenLeadHandler wires the handler.
func NewReopenLeadHandler(leads crmlead.Repository, now func() time.Time) ReopenLeadHandler {
	if leads == nil || now == nil {
		panic("command: NewReopenLeadHandler leads repository and clock required")
	}
	return ReopenLeadHandler{leads: leads, now: now}
}

// Handle reopens the lead. A lead that is not lost is [ErrLeadNotLost].
func (h ReopenLeadHandler) Handle(ctx context.Context, cmd ReopenLeadCommand) error {
	if cmd.TenantID.IsZero() || cmd.LeadID.IsZero() || cmd.ReopenedByMembershipID == "" {
		return errors.New("crm reopen: tenant, lead and member required")
	}
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.TenantID, cmd.LeadID, func(l *crmlead.CrmLead) (bool, error) {
		if !leadInScope(l, cmd.OnlyAssignedTo) {
			return false, crmlead.ErrNotFound
		}
		if err := l.Reopen(cmd.ReopenedByMembershipID, now); err != nil {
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
	case errors.Is(err, crmlead.ErrNotLost):
		return ErrLeadNotLost
	default:
		return err
	}
}
