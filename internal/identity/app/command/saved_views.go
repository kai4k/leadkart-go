package command

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
)

// SavedViewLists answers every list a view may be saved for. It is a function because the list
// registry seals after Identity is wired.
type SavedViewLists func() (savedview.Lists, error)

// ManagerReader reads the managers above a member (the reporting-tree adapter).
type ManagerReader interface {
	Ancestors(ctx context.Context, tenantID tenancy.ID, memberID string) ([]hierarchy.Node, error)
}

// SavedViewCommands saves, changes, archives and defaults a member's list views. Actor is the
// signed-in member; the caller refuses a request with none.
type SavedViewCommands struct {
	uow      pg.UnitOfWork
	locker   savedview.OwnerListLocker
	views    savedview.Repository
	defaults savedview.DefaultRepository
	chain    ManagerReader
	lists    SavedViewLists
	newID    func() savedview.ID
	now      func() time.Time
}

// NewSavedViewCommands wires the handlers.
func NewSavedViewCommands(
	uow pg.UnitOfWork, locker savedview.OwnerListLocker, views savedview.Repository, defaults savedview.DefaultRepository,
	chain ManagerReader, lists SavedViewLists, newID func() savedview.ID, now func() time.Time,
) SavedViewCommands {
	if uow == nil || locker == nil || views == nil || defaults == nil || chain == nil || lists == nil || newID == nil || now == nil {
		panic("command: NewSavedViewCommands: every dependency is required")
	}
	return SavedViewCommands{uow: uow, locker: locker, views: views, defaults: defaults, chain: chain, lists: lists, newID: newID, now: now}
}

// CreateSavedViewCommand saves a new view.
type CreateSavedViewCommand struct {
	TenantID   tenancy.ID
	Actor      memberid.ID
	ListKey    string
	Name       string
	Visibility string
	Payload    []byte
	Alerts     bool
}

// Create saves a view. The count and the insert hold one lock, so the cap cannot be passed.
func (h SavedViewCommands) Create(ctx context.Context, c CreateSavedViewCommand) (savedview.ID, error) {
	lists, err := h.lists()
	if err != nil {
		return "", err
	}
	payload, err := decodeViewPayload(c.Payload)
	if err != nil {
		return "", err
	}
	id := h.newID()
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.locker.LockOwnerList(ctx, c.TenantID, c.Actor, c.ListKey); err != nil {
			return err
		}
		live, err := h.views.CountLive(ctx, c.TenantID, c.Actor, c.ListKey)
		if err != nil {
			return err
		}
		v, err := savedview.New(savedview.NewParams{
			ID: id, TenantID: c.TenantID, Owner: c.Actor, Lists: lists, ListKey: c.ListKey,
			Name: c.Name, Visibility: c.Visibility, Payload: payload, Alerts: c.Alerts, LiveCount: live, Now: h.now(),
		})
		if err != nil {
			return err
		}
		return h.views.Add(ctx, v)
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// UpdateSavedViewCommand changes what is set: a nil field is left as it is.
type UpdateSavedViewCommand struct {
	TenantID   tenancy.ID
	Actor      memberid.ID
	ViewID     savedview.ID
	Name       *string
	Visibility *string
	Payload    []byte
	Alerts     *bool
}

// Update renames, re-shares or re-saves a view. Only its owner may; anyone else is told it
// does not exist.
func (h SavedViewCommands) Update(ctx context.Context, c UpdateSavedViewCommand) error {
	lists, err := h.lists()
	if err != nil {
		return err
	}
	var payload *savedview.Payload
	if c.Payload != nil {
		p, err := decodeViewPayload(c.Payload)
		if err != nil {
			return err
		}
		payload = &p
	}
	return h.views.UpdateByID(ctx, c.TenantID, c.ViewID, func(v *savedview.View) (bool, error) {
		if v.Owner() != c.Actor || v.IsArchived() {
			return false, savedview.ErrNotFound
		}
		return applySavedViewChanges(v, c, payload, lists, h.now())
	})
}

func applySavedViewChanges(
	v *savedview.View, c UpdateSavedViewCommand, payload *savedview.Payload, lists savedview.Lists, now time.Time,
) (bool, error) {
	var changes []func() (bool, error)
	if c.Name != nil {
		changes = append(changes, func() (bool, error) { return v.Rename(*c.Name, now) })
	}
	if c.Visibility != nil {
		changes = append(changes, func() (bool, error) { return v.ChangeVisibility(*c.Visibility, now) })
	}
	if payload != nil {
		changes = append(changes, func() (bool, error) { return v.ChangePayload(lists, *payload, now) })
	}
	if c.Alerts != nil {
		changes = append(changes, func() (bool, error) { return v.ChangeAlerts(lists, *c.Alerts, now) })
	}
	persist := false
	for _, change := range changes {
		changed, err := change()
		if err != nil {
			return false, err
		}
		persist = persist || changed
	}
	return persist, nil
}

// ArchiveSavedViewCommand retires a view.
type ArchiveSavedViewCommand struct {
	TenantID tenancy.ID
	Actor    memberid.ID
	ViewID   savedview.ID
	// ActorIsAdmin lets a company admin archive a view someone else saved.
	ActorIsAdmin bool
}

// Archive retires a view: its owner or a company admin. Archiving twice succeeds.
func (h SavedViewCommands) Archive(ctx context.Context, c ArchiveSavedViewCommand) error {
	return h.views.UpdateByID(ctx, c.TenantID, c.ViewID, func(v *savedview.View) (bool, error) {
		if v.Owner() != c.Actor && !c.ActorIsAdmin {
			return false, savedview.ErrNotFound
		}
		return v.Archive(h.now()), nil
	})
}

// SetDefaultSavedViewCommand chooses the view a list opens with; an empty ViewID clears it.
type SetDefaultSavedViewCommand struct {
	TenantID tenancy.ID
	Actor    memberid.ID
	ListKey  string
	ViewID   savedview.ID
}

// SetDefault chooses or clears the actor's default view of a list.
func (h SavedViewCommands) SetDefault(ctx context.Context, c SetDefaultSavedViewCommand) error {
	lists, err := h.lists()
	if err != nil {
		return err
	}
	if _, ok := lists[c.ListKey]; !ok {
		return savedview.ErrUnknownList
	}
	// The owner-list lock serialises the choices, so the update-or-add cannot race.
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.locker.LockOwnerList(ctx, c.TenantID, c.Actor, c.ListKey); err != nil {
			return err
		}
		return h.chooseDefault(ctx, c)
	})
}

func (h SavedViewCommands) chooseDefault(ctx context.Context, c SetDefaultSavedViewCommand) error {
	if !c.ViewID.IsZero() {
		if err := h.mustSee(ctx, c); err != nil {
			return err
		}
	}
	mutate := func(d *savedview.Default) (bool, error) { return d.Choose(c.ViewID, h.now()), nil }
	err := h.defaults.UpdateByKeys(ctx, c.TenantID, c.Actor, c.ListKey, mutate)
	if !errors.Is(err, savedview.ErrNotFound) {
		return err
	}
	d := savedview.NewDefault(c.TenantID, c.Actor, c.ListKey, h.now())
	d.Choose(c.ViewID, h.now())
	return h.defaults.Add(ctx, d)
}

// mustSee refuses a default the actor cannot open: not this list's, archived, or not shared.
func (h SavedViewCommands) mustSee(ctx context.Context, c SetDefaultSavedViewCommand) error {
	v, err := h.views.GetByID(ctx, c.TenantID, c.ViewID)
	if err != nil {
		return err
	}
	nodes, err := h.chain.Ancestors(ctx, tenancy.ID(c.TenantID.String()), c.Actor.String())
	if err != nil {
		return err
	}
	managers := make([]memberid.ID, len(nodes))
	for i, n := range nodes {
		managers[i] = memberid.ID(n.ID)
	}
	if v.ListKey() != c.ListKey || !v.VisibleTo(c.Actor, managers) {
		return savedview.ErrNotFound
	}
	return nil
}
