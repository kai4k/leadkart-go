package bankaccount_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
)

var now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func valid() bankaccount.Fields {
	return bankaccount.Fields{Name: " HDFC current ", Bank: "HDFC Bank", Branch: "Andheri", IFSC: "hdfc0000123", AccountNumber: "50100012345678"}
}

func TestNewAccount(t *testing.T) {
	t.Parallel()
	a, err := bankaccount.NewAccount("a1", "t1", valid(), "m1", now)
	require.NoError(t, err)
	require.True(t, a.Active())
	require.Equal(t, "HDFC current", a.Fields().Name, "trimmed")
	require.Equal(t, "HDFC0000123", a.Fields().IFSC, "upper-cased")
	require.Equal(t, "HDFC current, HDFC Bank, Andheri, ****5678", a.Label(), "the slip prints the last four digits only")

	tests := map[string]func(*bankaccount.Fields){
		"name missing":      func(f *bankaccount.Fields) { f.Name = "  " },
		"bank missing":      func(f *bankaccount.Fields) { f.Bank = "" },
		"ifsc malformed":    func(f *bankaccount.Fields) { f.IFSC = "HDFC123" },
		"number too short":  func(f *bankaccount.Fields) { f.AccountNumber = "12345" },
		"number not digits": func(f *bankaccount.Fields) { f.AccountNumber = "50100A12345678" },
	}
	for name, mut := range tests {
		f := valid()
		mut(&f)
		_, err := bankaccount.NewAccount("a1", "t1", f, "m1", now)
		require.ErrorIs(t, err, bankaccount.ErrInvalid, name)
	}
}

func TestEditAndActive(t *testing.T) {
	t.Parallel()
	a, err := bankaccount.NewAccount("a1", "t1", valid(), "m1", now)
	require.NoError(t, err)
	f := valid()
	f.Branch = "Bandra"
	later := now.Add(time.Hour)
	require.NoError(t, a.Edit(f, later))
	require.Equal(t, "Bandra", a.Fields().Branch)
	require.Equal(t, later, a.UpdatedAt())
	f.IFSC = "bad"
	require.ErrorIs(t, a.Edit(f, later), bankaccount.ErrInvalid)
	require.Equal(t, "Bandra", a.Fields().Branch, "a refused edit changes nothing")
	a.Deactivate(later)
	require.False(t, a.Active())
	a.Activate(later)
	require.True(t, a.Active())
}

func TestMaskedNumber(t *testing.T) {
	t.Parallel()
	require.Equal(t, "****1234", bankaccount.MaskedNumber("9876541234"))
	require.Equal(t, "123", bankaccount.MaskedNumber("123"))
}
