package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
)

// CompanyOffsetReader answers a company's civil-time offset, which decides its business day.
type CompanyOffsetReader interface {
	OffsetMinutes(ctx context.Context, tenantID tenancy.ID) (int, error)
}

// SeriesDeps is what every series command needs.
type SeriesDeps struct {
	Repo    taskseries.Repository
	Members MembershipReader
	Offsets CompanyOffsetReader
	Now     func() time.Time
}

func (d SeriesDeps) check() {
	if d.Repo == nil || d.Members == nil || d.Offsets == nil || d.Now == nil {
		panic("command: series dependencies required")
	}
}

func (d SeriesDeps) businessDay(ctx context.Context, tenantID tenancy.ID) (day time.Time, offsetMinutes int, err error) {
	off, err := d.Offsets.OffsetMinutes(ctx, tenantID)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("tasks series: offset: %w", err)
	}
	return expiry.BusinessDay(d.Now(), off), off, nil
}

// people checks the assignee and fills the reviewer, as a manual create does.
func (d SeriesDeps) people(ctx context.Context, tenantID tenancy.ID, creator string, def taskseries.Definition) (taskseries.Definition, error) {
	ok, err := d.Members.ExistsCurrentInTenant(ctx, tenantID, def.AssigneeID)
	if err != nil {
		return def, fmt.Errorf("tasks series: membership probe: %w", err)
	}
	if !ok {
		return def, ErrInvalidAssignee
	}
	def.ReviewerID, err = resolveReviewer(ctx, d.Members, tenantID, def.ReviewRequired, def.ReviewerID, creator, def.AssigneeID)
	return def, err
}

// CreateSeriesCommand starts a recurring task.
type CreateSeriesCommand struct {
	TenantID   tenancy.ID
	Actor      string
	Definition taskseries.Definition
}

// CreateSeriesHandler runs [CreateSeriesCommand].
type CreateSeriesHandler struct {
	deps  SeriesDeps
	newID func() taskseries.ID
}

// NewCreateSeriesHandler wires the handler.
func NewCreateSeriesHandler(deps SeriesDeps, newID func() taskseries.ID) CreateSeriesHandler {
	deps.check()
	if newID == nil {
		panic("command: NewCreateSeriesHandler newID required")
	}
	return CreateSeriesHandler{deps: deps, newID: newID}
}

// Handle adds the series.
func (h CreateSeriesHandler) Handle(ctx context.Context, cmd CreateSeriesCommand) (taskseries.ID, error) {
	def, err := h.deps.people(ctx, cmd.TenantID, cmd.Actor, cmd.Definition)
	if err != nil {
		return "", err
	}
	day, _, err := h.deps.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return "", err
	}
	s, err := taskseries.New(taskseries.NewParams{
		ID: h.newID(), TenantID: cmd.TenantID, CreatedBy: cmd.Actor, Definition: def, BusinessDay: day, Now: h.deps.Now(),
	})
	if err != nil {
		return "", fmt.Errorf("tasks series create: %w", err)
	}
	if err := h.deps.Repo.Add(ctx, s); err != nil {
		return "", fmt.Errorf("tasks series create: persist: %w", err)
	}
	return s.ID(), nil
}

// SeriesWriter is who asks to change a series. MayReassign says whether they hold the reassign permission
// over an assignee; nil when they do not.
type SeriesWriter struct {
	Actor       string
	MayReassign func(assignee string) bool
}

// check refuses the assignee among others: they must not rewrite the review rules of their own work.
func (w SeriesWriter) check(s *taskseries.Series) error {
	assignee := s.Definition().AssigneeID
	if w.Actor == s.CreatedBy() || (w.Actor != assignee && w.MayReassign != nil && w.MayReassign(assignee)) {
		return nil
	}
	return ErrNotSeriesManager
}

// ChangeSeriesCommand edits a series; Edit applies the fields the caller sent to the stored definition.
type ChangeSeriesCommand struct {
	TenantID tenancy.ID
	SeriesID taskseries.ID
	Writer   SeriesWriter
	Edit     func(taskseries.Definition) taskseries.Definition
}

// ChangeSeriesHandler runs [ChangeSeriesCommand].
type ChangeSeriesHandler struct{ deps SeriesDeps }

// NewChangeSeriesHandler wires the handler.
func NewChangeSeriesHandler(deps SeriesDeps) ChangeSeriesHandler {
	deps.check()
	return ChangeSeriesHandler{deps: deps}
}

// Handle stores the edited definition. Tasks already raised keep theirs.
func (h ChangeSeriesHandler) Handle(ctx context.Context, cmd ChangeSeriesCommand) error {
	day, _, err := h.deps.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return err
	}
	current, err := h.deps.Repo.GetByID(ctx, cmd.TenantID, cmd.SeriesID)
	if err != nil {
		return fmt.Errorf("tasks series change: %w", err)
	}
	// The people are checked before the row lock (they are other reads); the lock then keeps whatever
	// another edit stored, and refuses only if it moved the people that were checked.
	want := cmd.Edit(current.Definition())
	checked, err := h.deps.people(ctx, cmd.TenantID, current.CreatedBy(), want)
	if err != nil {
		return err
	}
	return h.deps.Repo.UpdateByID(ctx, cmd.TenantID, cmd.SeriesID, func(s *taskseries.Series) (bool, error) {
		if err := cmd.Writer.check(s); err != nil {
			return false, err
		}
		def := cmd.Edit(s.Definition())
		// Moving the work to another person is reassigning it, which only a lead may do.
		if def.AssigneeID != s.Definition().AssigneeID && cmd.Writer.MayReassign == nil {
			return false, ErrNotSeriesManager
		}
		if def.AssigneeID != want.AssigneeID || def.ReviewRequired != want.ReviewRequired || def.ReviewerID != want.ReviewerID {
			return false, ErrSeriesChanged
		}
		def.ReviewerID = checked.ReviewerID
		return true, s.Change(def, day)
	})
}

// SetSeriesActiveCommand pauses (Active false) or resumes a series.
type SetSeriesActiveCommand struct {
	TenantID tenancy.ID
	SeriesID taskseries.ID
	Writer   SeriesWriter
	Active   bool
}

// SetSeriesActiveHandler runs [SetSeriesActiveCommand].
type SetSeriesActiveHandler struct{ deps SeriesDeps }

// NewSetSeriesActiveHandler wires the handler.
func NewSetSeriesActiveHandler(deps SeriesDeps) SetSeriesActiveHandler {
	deps.check()
	return SetSeriesActiveHandler{deps: deps}
}

// Handle changes the state; asking for the current state changes nothing.
func (h SetSeriesActiveHandler) Handle(ctx context.Context, cmd SetSeriesActiveCommand) error {
	day, _, err := h.deps.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return err
	}
	return h.deps.Repo.UpdateByID(ctx, cmd.TenantID, cmd.SeriesID, func(s *taskseries.Series) (bool, error) {
		if err := cmd.Writer.check(s); err != nil {
			return false, err
		}
		if cmd.Active {
			return s.Resume(cmd.Writer.Actor, h.deps.Now(), day), nil
		}
		return s.Pause(cmd.Writer.Actor, h.deps.Now()), nil
	})
}

// PauseDepartedSeriesCommand pauses the series of an occurrence its people could not be given.
type PauseDepartedSeriesCommand struct {
	TenantID   tenancy.ID
	SeriesID   taskseries.ID
	AssigneeID string
	ReviewerID string
}

// PauseDepartedSeriesHandler runs [PauseDepartedSeriesCommand].
type PauseDepartedSeriesHandler struct {
	repo taskseries.Repository
	now  func() time.Time
}

// NewPauseDepartedSeriesHandler wires the handler.
func NewPauseDepartedSeriesHandler(repo taskseries.Repository, now func() time.Time) PauseDepartedSeriesHandler {
	if repo == nil || now == nil {
		panic("command: NewPauseDepartedSeriesHandler repo and now required")
	}
	return PauseDepartedSeriesHandler{repo: repo, now: now}
}

// Handle pauses; a series already paused or since given to others is left alone.
func (h PauseDepartedSeriesHandler) Handle(ctx context.Context, cmd PauseDepartedSeriesCommand) error {
	return h.repo.UpdateByID(ctx, cmd.TenantID, cmd.SeriesID, func(s *taskseries.Series) (bool, error) {
		return s.PauseDeparted(cmd.AssigneeID, cmd.ReviewerID, h.now()), nil
	})
}

// OccurSeriesCommand raises a series' next occurrence if its business day has started.
type OccurSeriesCommand struct {
	TenantID tenancy.ID
	SeriesID taskseries.ID
}

// OccurSeriesHandler runs [OccurSeriesCommand].
type OccurSeriesHandler struct{ deps SeriesDeps }

// NewOccurSeriesHandler wires the handler.
func NewOccurSeriesHandler(deps SeriesDeps) OccurSeriesHandler {
	deps.check()
	return OccurSeriesHandler{deps: deps}
}

// Handle publishes the occurrence and moves the series on, in one transaction.
func (h OccurSeriesHandler) Handle(ctx context.Context, cmd OccurSeriesCommand) error {
	day, off, err := h.deps.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return err
	}
	return h.deps.Repo.UpdateByID(ctx, cmd.TenantID, cmd.SeriesID, func(s *taskseries.Series) (bool, error) {
		return s.Occur(day, off, h.deps.Now()), nil
	})
}
