package bridges_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
)

// PUR-I26: a lead's state is free text; the place of supply is its GST state code, whichever way it
// was typed, and nothing for text that names no state.
func TestStateCodeOf(t *testing.T) {
	t.Parallel()
	for typed, want := range map[string]string{
		"29": "29", "7": "07", "KA": "29", "ka": "29", "Karnataka": "29", " karnataka ": "29",
		"Tamil Nadu": "33", "": "", "Bangalore": "", "99": "", "XX": "",
	} {
		if got := bridges.StateCodeOf(typed); got != want {
			t.Errorf("StateCodeOf(%q) = %q, want %q", typed, got, want)
		}
	}
}
