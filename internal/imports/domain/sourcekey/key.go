// Package sourcekey owns the source-key ledger (ADR 0081): which record each imported row became,
// per company, kind and source key. A key is claimed once, by the import that landed its row, and is
// never changed or deleted; a later import of the same key finds it already there. Keys are unique per
// (company, kind) only: MARG numbers items and accounts apart, so product 1001 and supplier 1001 are
// two keys, and a link looks up its parent's kind only.
//
// The kind is a bulk-import kind: the app layer parses it against the closed list (bulkimport.Kinds),
// and the CHECK of imports.source_keys holds the same list.
package sourcekey

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

// ErrInvalid is returned for a key that breaks an invariant.
var ErrInvalid = errors.New("sourcekey: invalid")

// MaxRunes is the longest source key, in runes (bulkimport.MaxSourceKeyRunes, pinned equal by a test
// in app/command, and the CHECK of imports.source_keys).
const MaxRunes = 200

// NewKeyInput is a key as the import that landed it claims it.
type NewKeyInput struct {
	TenantID  tenant.ID
	Kind      string
	SourceKey string
	// RecordID is the record the row landed as.
	RecordID string
	ImportID string
	// Actor is who landed the row: exactly one of a member or an operator person.
	Actor importlog.Actor
	Now   time.Time
}

// Key is one claimed source key (a value: it never changes once claimed).
type Key struct {
	tenantID  tenant.ID
	kind      string
	sourceKey string
	recordID  string
	importID  string
	actor     importlog.Actor
	createdAt time.Time
}

// NewKey validates a claim: a company, a kind, a key of 1 to [MaxRunes] runes (compared exactly), a
// record, an import and exactly one actor.
func NewKey(in NewKeyInput) (Key, error) {
	switch {
	case in.TenantID.IsZero():
		return Key{}, fmt.Errorf("%w: tenant required", ErrInvalid)
	case strings.TrimSpace(in.Kind) == "":
		return Key{}, fmt.Errorf("%w: kind required", ErrInvalid)
	case strings.TrimSpace(in.SourceKey) == "":
		return Key{}, fmt.Errorf("%w: source key required", ErrInvalid)
	case utf8.RuneCountInString(in.SourceKey) > MaxRunes:
		return Key{}, fmt.Errorf("%w: source key longer than %d characters", ErrInvalid, MaxRunes)
	case strings.TrimSpace(in.RecordID) == "" || strings.TrimSpace(in.ImportID) == "":
		return Key{}, fmt.Errorf("%w: record and import required", ErrInvalid)
	case in.Now.IsZero():
		return Key{}, fmt.Errorf("%w: time required", ErrInvalid)
	}
	if err := in.Actor.CheckAuthor(); err != nil {
		return Key{}, fmt.Errorf("%w: claimed by: %w", ErrInvalid, err)
	}
	return Key{tenantID: in.TenantID, kind: in.Kind, sourceKey: in.SourceKey, recordID: in.RecordID,
		importID: in.ImportID, actor: in.Actor, createdAt: in.Now.UTC()}, nil
}

// UnmarshalFromDB rehydrates a stored key. It does not validate.
func UnmarshalFromDB(tenantID tenant.ID, kind, sourceKey, recordID, importID string, actor importlog.Actor, createdAt time.Time) Key {
	return Key{tenantID: tenantID, kind: kind, sourceKey: sourceKey, recordID: recordID, importID: importID, actor: actor, createdAt: createdAt}
}

// TenantID returns the company.
func (k Key) TenantID() tenant.ID { return k.tenantID }

// Kind returns the kind the key is of.
func (k Key) Kind() string { return k.kind }

// SourceKey returns the key.
func (k Key) SourceKey() string { return k.sourceKey }

// RecordID returns the record the row landed as.
func (k Key) RecordID() string { return k.recordID }

// ImportID returns the import that claimed the key.
func (k Key) ImportID() string { return k.importID }

// Actor returns who claimed it.
func (k Key) Actor() importlog.Actor { return k.actor }

// CreatedAt returns when it was claimed.
func (k Key) CreatedAt() time.Time { return k.createdAt }
