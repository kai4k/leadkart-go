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
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/sourcekey"
)

// ClaimKeysCommand records the source keys a chunk of a per-row kind landed: key → record id.
type ClaimKeysCommand struct {
	TenantID tenant.ID
	ImportID string
	Kind     bulkimport.Kind
	Actor    bulkimport.Actor
	IDs      map[string]string
}

// ClaimKeysHandler claims a chunk's landed keys and resolves the open inbox rows of those keys with
// their record (a re-run, or a retried row, whose key now landed). It runs only inside the chunk's
// transaction (the bulkimport.Ledger bridge, ADR 0072/0081): without one it is [pg.ErrNoActiveTx].
type ClaimKeysHandler struct {
	keys  sourcekey.Ledger
	inbox inbox.Repository
	now   func() time.Time
}

// NewClaimKeysHandler wires the handler.
func NewClaimKeysHandler(keys sourcekey.Ledger, rows inbox.Repository, now func() time.Time) ClaimKeysHandler {
	if keys == nil || rows == nil || now == nil {
		panic("imports command: NewClaimKeysHandler keys, inbox and now required")
	}
	return ClaimKeysHandler{keys: keys, inbox: rows, now: now}
}

// Handle claims every key or none: a key claimed already is [bulkimport.ErrConflict] (wrapping
// [sourcekey.ErrTaken]) and the caller's transaction rolls back. A key's open rows resolve as
// created (the key's record landed now).
func (h ClaimKeysHandler) Handle(ctx context.Context, cmd ClaimKeysCommand) error {
	if err := pg.RequireTx(ctx); err != nil {
		return err
	}
	if len(cmd.IDs) == 0 {
		return nil
	}
	now, by := h.now(), logActor(cmd.Actor.MembershipID, cmd.Actor.OperatorPersonID)
	names := slices.Sorted(maps.Keys(cmd.IDs))
	keys := make([]sourcekey.Key, 0, len(names))
	for _, s := range names {
		k, err := sourcekey.NewKey(sourcekey.NewKeyInput{TenantID: cmd.TenantID, Kind: string(cmd.Kind), SourceKey: s,
			RecordID: cmd.IDs[s], ImportID: cmd.ImportID, Actor: by, Now: now})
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
		return true, r.Resolve(cmd.IDs[r.SourceKey()], inbox.LandedCreated, now)
	})
	if err != nil {
		return fmt.Errorf("claim keys: resolve held rows: %w", err)
	}
	return nil
}
