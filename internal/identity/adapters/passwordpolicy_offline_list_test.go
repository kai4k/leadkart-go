package adapters_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

func TestOfflinePasswordList_FlagsKnownWeakPasswords(t *testing.T) {
	t.Parallel()
	c := adapters.NewOfflinePasswordList()
	cases := []string{
		"password",
		"PASSWORD",   // case-insensitive
		" password ", // outer whitespace stripped
		"password123",
		"123456",
		"qwerty",
		"admin",
		"root",
		"changeme",
		"leadkart", // LeadKart-specific
		"leadkart_app",
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			breached, err := c.IsBreached(t.Context(), raw)
			if err != nil {
				t.Fatalf("IsBreached: %v", err)
			}
			if !breached {
				t.Errorf("IsBreached(%q) = false, want true", raw)
			}
		})
	}
}

func TestOfflinePasswordList_AcceptsStrongPasswords(t *testing.T) {
	t.Parallel()
	c := adapters.NewOfflinePasswordList()
	cases := []string{
		"correct-horse-battery-staple-1234",
		"P@ssw0rd-th@t-1s-actually-strong-9876",
		"7zR9Q$kLmW4#vXp8",
		"my-uncommon-paraphrase-7382",
		// The dev superadmin, web live-suite and Go http passwords stay valid.
		"LeadKart!Dev2026", "Live!Suite-2026-New-7q", "Live!Suite-2026-Pw-9x",
		"Tr0ub4dor&3-newly-strong", "Correct-Horse-Battery-9!", "Member-Pass-2026!x", "R1ver-Stone-42",
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			breached, err := c.IsBreached(t.Context(), raw)
			if err != nil {
				t.Fatalf("IsBreached: %v", err)
			}
			if breached {
				t.Errorf("IsBreached(%q) = true, want false (strong password)", raw)
			}
		})
	}
}

// Password spraying tries the common passwords that pass a composition policy (an
// upper-case letter, a digit, a symbol, 8 characters): a common word with a digits and
// symbols tail, often with leetspeak. NIST SP 800-63B §5.1.1.2 asks for exactly these to
// be refused at every password set (the compensating control of the per-person sign-in
// limit, ADR 0068 D11 addendum 2).
func TestOfflinePasswordList_FlagsCommonWordsBehindDecorations(t *testing.T) {
	t.Parallel()
	c := adapters.NewOfflinePasswordList()
	for _, raw := range []string{
		"Password@123", "Welcome@123", "Admin@2025", "P@ssw0rd", "P@ssw0rd1!", "Passw0rd#2026",
		"India@123", "Bharat#1947", "Pharma@123", "Leadkart@2026", "Krishna@123", "Sairam@1234",
		"Qwerty@123", "Abcd@1234", "Welc0me!", "Adm1n@123", "Medical@123", "Cricket@11",
		"Aaaaaaa1!", "Abcdefg1!",
		// Review PSR-M2: decorations in front and inside, a doubled word, a non-ASCII repeat.
		"@123Password", "123Welcome!", "Pass@word1", "PasswordPassword1!", "#2026Pharma", "ककककक1!",
	} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			breached, err := c.IsBreached(t.Context(), raw)
			if err != nil {
				t.Fatal(err)
			}
			if !breached {
				t.Errorf("IsBreached(%q) = false, want true (a common word behind a decoration)", raw)
			}
		})
	}
}

// The decoration rule matches the whole password: a common word inside a longer
// passphrase, or a word that is merely not on the list, stays allowed.
func TestOfflinePasswordList_KeepsPassphrasesThatOnlyContainACommonWord(t *testing.T) {
	t.Parallel()
	c := adapters.NewOfflinePasswordList()
	for _, raw := range []string{
		"Password-Manager-Generated-x7Q!", "Welcome-to-the-jungle-42!", "Correct-Horse-Battery-9!a1b2c3d4",
		"Mumbai2Pune@Express7", "Zebra@1234Kite",
	} {
		breached, err := c.IsBreached(t.Context(), raw)
		if err != nil {
			t.Fatal(err)
		}
		if breached {
			t.Errorf("IsBreached(%q) = true, want false", raw)
		}
	}
}

func TestOfflinePasswordList_PreservesInternalWhitespace(t *testing.T) {
	// Passphrase with spaces must not collapse to the spaceless form;
	// normaliser trims outer whitespace only.
	t.Parallel()
	c := adapters.NewOfflinePasswordListWith([]string{"correcthorsebatterystaple"})
	breached, _ := c.IsBreached(t.Context(), "correct horse battery staple")
	if breached {
		t.Error("internal whitespace should produce different canonicalisation")
	}
}

func TestOfflinePasswordList_NewOfflinePasswordListWith_FiltersEmpty(t *testing.T) {
	// Empty strings in the seed must not make every password look breached.
	t.Parallel()
	c := adapters.NewOfflinePasswordListWith([]string{"", "  ", "password"})
	if c.Size() != 1 {
		t.Errorf("Size = %d, want 1 (empty entries filtered)", c.Size())
	}
	breached, _ := c.IsBreached(t.Context(), "anything")
	if breached {
		t.Error("non-seeded password reported as breached")
	}
}

func TestOfflinePasswordList_DefaultListSize_Sanity(t *testing.T) {
	t.Parallel()
	c := adapters.NewOfflinePasswordList()
	// At least 30 entries — guard against accidental empty-list regression.
	if c.Size() < 30 {
		t.Errorf("default offline list too short: %d entries (want ≥30)", c.Size())
	}
}
