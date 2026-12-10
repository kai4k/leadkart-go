package command

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// hold keeps the chunk's to-fix rows in the inbox and answers how many are new there. An identical
// row twice in the chunk is held once; a row whose open twin (same kind, key and payload) is held
// already refreshes the twin (its reasons, the parent it waits for, its last import) and is not new:
// the import that first held it still counts it (pre-flight m19). The repository does both in one
// statement against the open-twin unique index, so two concurrent holds of one row leave one open
// row. A row whose key is the problem (blank, too long, or holding U+0000) is held without one, its
// payload keeping what was sent; no U+0000 reaches Postgres (bulkimport.Held.WithoutNUL).
func (h LandRowsHandler) hold(ctx context.Context, cmd LandRowsCommand, by importlog.Actor, now time.Time) (int, error) {
	var fresh []*inbox.Row
	for _, held := range cmd.Holds {
		held, err := held.WithoutNUL() // no Postgres text or jsonb value holds U+0000, whichever kind built the row
		if err != nil {
			return 0, fmt.Errorf("hold rows: %w", err)
		}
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
		if !hasTwin(fresh, r) {
			fresh = append(fresh, r)
		}
	}
	if len(fresh) == 0 {
		return 0, nil
	}
	added, err := h.inbox.AddOrRefreshTwins(ctx, fresh...)
	if err != nil {
		return 0, fmt.Errorf("hold rows: %w", err)
	}
	return added, nil
}

// heldKey is the key a row is held under: "" when the key itself is to fix ([bulkimport.SourceKeyCode]).
func heldKey(key string) string {
	if bulkimport.SourceKeyCode(key) != "" {
		return ""
	}
	return key
}

// hasTwin reports whether rows holds r's twin (same key and fingerprint; one chunk is one kind).
func hasTwin(rows []*inbox.Row, r *inbox.Row) bool {
	for _, o := range rows {
		if o.SourceKey() == r.SourceKey() && bytes.Equal(o.Fingerprint(), r.Fingerprint()) {
			return true
		}
	}
	return false
}
