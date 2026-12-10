package command

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/sourcekey"
)

// LandRowsCommand is one chunk's ledger steps (ADR 0081): the source keys its landed rows claim
// (key → record id), which of them landed incomplete, and its to-fix rows to hold in the Import inbox.
type LandRowsCommand struct {
	TenantID   tenant.ID
	ImportID   string
	Kind       bulkimport.Kind
	Actor      bulkimport.Actor
	Claims     map[string]string
	Incomplete map[string]bool
	Holds      []bulkimport.Held
}

// LandRowsHandler runs a chunk's ledger steps, claims first, then holds. The order is the contract:
// a claim resolves the open rows of its keys, so holding first would resolve the chunk's own to-fix
// rows of a landed key (a duplicate in the workbook) with another row's record while the answer
// says to fix. It runs only inside the chunk's transaction (the bulkimport.Ledger bridge, ADR
// 0072/0081): without one it is [pg.ErrNoActiveTx] and nothing is written.
type LandRowsHandler struct {
	keys  sourcekey.Ledger
	inbox inbox.Repository
	now   func() time.Time
	newID func() inbox.ID
}

// NewLandRowsHandler wires the handler.
func NewLandRowsHandler(keys sourcekey.Ledger, rows inbox.Repository, now func() time.Time, newID func() inbox.ID) LandRowsHandler {
	if keys == nil || rows == nil || now == nil || newID == nil {
		panic("imports command: NewLandRowsHandler keys, inbox, now and newID required")
	}
	return LandRowsHandler{keys: keys, inbox: rows, now: now, newID: newID}
}

// ErrNotPerRow is a ledger step for a kind that does not land per row (users and leads keep the
// all-or-nothing contract, ADR 0081).
var ErrNotPerRow = errors.New("imports: the kind does not land per row")

// Handle claims cmd.Claims, then holds cmd.Holds, and answers how many held rows are new to the
// inbox. A key claimed already is [bulkimport.ErrConflict] (wrapping [sourcekey.ErrTaken]): the
// caller's transaction rolls back whole.
func (h LandRowsHandler) Handle(ctx context.Context, cmd LandRowsCommand) (int, error) {
	if !cmd.Kind.LandsPerRow() {
		return 0, fmt.Errorf("land rows: %q: %w", cmd.Kind, ErrNotPerRow)
	}
	if err := pg.RequireTx(ctx); err != nil {
		return 0, err
	}
	now, by := h.now(), logActor(cmd.Actor.MembershipID, cmd.Actor.OperatorPersonID)
	if err := h.claim(ctx, cmd, by, now); err != nil {
		return 0, err
	}
	return h.hold(ctx, cmd, by, now)
}

// claim records the landed keys, every one or none, and resolves the open inbox rows of those keys
// with their record, created or incomplete as it landed (the key's record landed now: a re-run, or a
// retried row).
func (h LandRowsHandler) claim(ctx context.Context, cmd LandRowsCommand, by importlog.Actor, now time.Time) error {
	if len(cmd.Claims) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(cmd.Claims))
	keys := make([]sourcekey.Key, 0, len(names))
	for _, s := range names {
		k, err := sourcekey.NewKey(sourcekey.NewKeyInput{TenantID: cmd.TenantID, Kind: string(cmd.Kind), SourceKey: s,
			RecordID: cmd.Claims[s], ImportID: cmd.ImportID, Actor: by, Now: now})
		if err != nil {
			return fmt.Errorf("claim keys: %w", err)
		}
		keys = append(keys, k)
	}
	if err := h.keys.AddAll(ctx, cmd.TenantID, keys); errors.Is(err, sourcekey.ErrTaken) {
		return fmt.Errorf("claim keys: %w: %w", bulkimport.ErrConflict, err)
	} else if err != nil {
		return fmt.Errorf("claim keys: %w", err)
	}
	err := h.inbox.UpdateOpenByKeys(ctx, cmd.TenantID, string(cmd.Kind), names, func(r *inbox.Row) (bool, error) {
		state := inbox.LandedCreated
		if cmd.Incomplete[r.SourceKey()] {
			state = inbox.LandedIncomplete
		}
		return true, r.Resolve(cmd.Claims[r.SourceKey()], state, now)
	})
	if err != nil {
		return fmt.Errorf("claim keys: resolve held rows: %w", err)
	}
	return nil
}
