package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/sourcekey"
)

// KnownKeysQuery asks which of keys of kind an import has claimed in the company.
type KnownKeysQuery struct {
	TenantID tenant.ID
	Kind     bulkimport.Kind
	Keys     []string
}

// KnownKey is a claimed key's record and the import that claimed it.
type KnownKey struct {
	RecordID string
	ImportID string
}

// KnownKeysHandler answers the claimed keys among a chunk's (the bulkimport.Ledger bridge's Known).
// It reads through the transaction on ctx when there is one, so a chunk sees its own claims.
type KnownKeysHandler struct {
	keys sourcekey.Ledger
}

// NewKnownKeysHandler wires the handler.
func NewKnownKeysHandler(keys sourcekey.Ledger) KnownKeysHandler {
	if keys == nil {
		panic("imports query: NewKnownKeysHandler keys required")
	}
	return KnownKeysHandler{keys: keys}
}

// Handle answers source key → its claim, for the claimed ones among q.Keys. A key no ledger can hold
// (bulkimport.SourceKeyCode: blank, over 200 runes, holding U+0000) is never read.
func (h KnownKeysHandler) Handle(ctx context.Context, q KnownKeysQuery) (map[string]KnownKey, error) {
	out := map[string]KnownKey{}
	asked := make([]string, 0, len(q.Keys))
	for _, k := range q.Keys {
		if bulkimport.SourceKeyCode(k) == "" { // a key no ledger holds is its row's problem (Triage), never read
			asked = append(asked, k)
		}
	}
	if len(asked) == 0 {
		return out, nil
	}
	keys, err := h.keys.GetByKeys(ctx, q.TenantID, string(q.Kind), asked)
	if err != nil {
		return nil, fmt.Errorf("known keys: %w", err)
	}
	for _, k := range keys {
		out[k.SourceKey()] = KnownKey{RecordID: k.RecordID(), ImportID: k.ImportID()}
	}
	return out, nil
}
