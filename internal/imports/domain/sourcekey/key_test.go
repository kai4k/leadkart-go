package sourcekey_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/sourcekey"
)

var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

func input() sourcekey.NewKeyInput {
	return sourcekey.NewKeyInput{
		TenantID: tenant.ID("0190a000-0000-7000-8000-00000000000a"), Kind: "products", SourceKey: "1001",
		RecordID: "0190e000-0000-7000-8000-000000000001", ImportID: "0190b000-0000-7000-8000-000000000001",
		Actor: importlog.Actor{OperatorPersonID: importlog.PersonID("0190a000-0000-7000-8000-0000000000ff")}, Now: t0,
	}
}

func TestNewKey(t *testing.T) {
	t.Parallel()
	k, err := sourcekey.NewKey(input())
	require.NoError(t, err)
	require.Equal(t, "products", k.Kind())
	require.Equal(t, "1001", k.SourceKey())
	require.Equal(t, "0190e000-0000-7000-8000-000000000001", k.RecordID())
	require.Equal(t, t0, k.CreatedAt())

	in := input()
	in.SourceKey = strings.Repeat("é", sourcekey.MaxRunes)
	_, err = sourcekey.NewKey(in)
	require.NoError(t, err)
}

func TestNewKey_Invariants(t *testing.T) {
	t.Parallel()
	member := membership.ID("0190a000-0000-7000-8000-0000000000aa")
	for name, change := range map[string]func(*sourcekey.NewKeyInput){
		"no tenant":    func(in *sourcekey.NewKeyInput) { in.TenantID = "" },
		"no kind":      func(in *sourcekey.NewKeyInput) { in.Kind = " " },
		"blank key":    func(in *sourcekey.NewKeyInput) { in.SourceKey = " " },
		"key too long": func(in *sourcekey.NewKeyInput) { in.SourceKey = strings.Repeat("k", sourcekey.MaxRunes+1) },
		"no record":    func(in *sourcekey.NewKeyInput) { in.RecordID = "" },
		"no import":    func(in *sourcekey.NewKeyInput) { in.ImportID = "" },
		"no actor":     func(in *sourcekey.NewKeyInput) { in.Actor = importlog.Actor{} },
		"two actors":   func(in *sourcekey.NewKeyInput) { in.Actor.MembershipID = member },
		"no time":      func(in *sourcekey.NewKeyInput) { in.Now = time.Time{} },
	} {
		in := input()
		change(&in)
		_, err := sourcekey.NewKey(in)
		require.ErrorIs(t, err, sourcekey.ErrInvalid, name)
	}
}

// The author rule is completeness.CheckAuthor's.
func TestNewKey_AuthorIsCheckAuthors(t *testing.T) {
	t.Parallel()
	in := input()
	in.Actor = importlog.Actor{}
	_, err := sourcekey.NewKey(in)
	require.ErrorIs(t, err, completeness.ErrAuthor)
}
