package command

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// HoldRowsCommand holds a chunk's to-fix rows in the Import inbox.
type HoldRowsCommand struct {
	TenantID tenant.ID
	ImportID string
	Kind     bulkimport.Kind
	Actor    bulkimport.Actor
	Rows     []bulkimport.Held
}

// HoldRowsHandler holds to-fix rows: a row whose open twin (same kind, key and payload) is already
// held refreshes the twin (its reasons, the parent it waits for, its last import); every other row is
// added, one statement for the chunk. A row whose key is the problem (blank, or too long) is held
// without one, its payload keeping what was sent. It runs only inside the chunk's transaction (the
// bulkimport.Ledger bridge): without one it is [pg.ErrNoActiveTx].
type HoldRowsHandler struct {
	inbox inbox.Repository
	now   func() time.Time
	newID func() inbox.ID
}

// NewHoldRowsHandler wires the handler.
func NewHoldRowsHandler(rows inbox.Repository, now func() time.Time, newID func() inbox.ID) HoldRowsHandler {
	if rows == nil || now == nil || newID == nil {
		panic("imports command: NewHoldRowsHandler inbox, now and newID required")
	}
	return HoldRowsHandler{inbox: rows, now: now, newID: newID}
}

// Handle holds cmd.Rows and answers how many are new to the inbox (a refreshed twin is not: the
// import that first held it still counts it, pre-flight m19). An identical row twice in one chunk is
// held once.
func (h HoldRowsHandler) Handle(ctx context.Context, cmd HoldRowsCommand) (int, error) {
	if err := pg.RequireTx(ctx); err != nil {
		return 0, err
	}
	now, by := h.now(), logActor(cmd.Actor.MembershipID, cmd.Actor.OperatorPersonID)
	var fresh []*inbox.Row
	keys := map[string]bool{}
	for _, held := range cmd.Rows {
		payload, fingerprint, err := canonicalPayload(held.Payload)
		if err != nil {
			return 0, fmt.Errorf("hold rows: %w", err)
		}
		r, err := inbox.NewRow(inbox.NewRowInput{ID: h.newID(), TenantID: cmd.TenantID, ImportID: cmd.ImportID, Kind: string(cmd.Kind),
			SourceKey: heldKey(held.SourceKey), Payload: payload, Fingerprint: fingerprint, Reasons: inboxReasons(held.Reasons),
			WaitingFor: inboxRef(held.WaitingFor), Actor: by, Now: now})
		if err != nil {
			return 0, fmt.Errorf("hold rows: %w", err)
		}
		if twinOf(fresh, r.SourceKey(), r.Fingerprint()) < 0 {
			fresh = append(fresh, r)
			keys[r.SourceKey()] = true
		}
	}
	if len(fresh) == 0 {
		return 0, nil
	}
	list := make([]string, 0, len(keys))
	for k := range keys {
		list = append(list, k)
	}
	err := h.inbox.UpdateOpenByKeys(ctx, cmd.TenantID, string(cmd.Kind), list, func(open *inbox.Row) (bool, error) {
		i := twinOf(fresh, open.SourceKey(), open.Fingerprint())
		if i < 0 {
			return false, nil
		}
		open.Refresh(fresh[i].Reasons(), fresh[i].WaitingFor(), cmd.ImportID, now)
		fresh = append(fresh[:i], fresh[i+1:]...)
		return true, nil
	})
	if err != nil {
		return 0, fmt.Errorf("hold rows: refresh twins: %w", err)
	}
	if len(fresh) == 0 {
		return 0, nil
	}
	if err := h.inbox.Add(ctx, fresh...); err != nil {
		return 0, fmt.Errorf("hold rows: %w", err)
	}
	return len(fresh), nil
}

// heldKey is the key a row is held under: "" when the key itself is to fix.
func heldKey(key string) string {
	if strings.TrimSpace(key) == "" || utf8.RuneCountInString(key) > bulkimport.MaxSourceKeyRunes {
		return ""
	}
	return key
}

// twinOf is the index in rows of the row with key and fingerprint; -1 when none.
func twinOf(rows []*inbox.Row, key string, fingerprint []byte) int {
	for i, r := range rows {
		if r.SourceKey() == key && bytes.Equal(r.Fingerprint(), fingerprint) {
			return i
		}
	}
	return -1
}
