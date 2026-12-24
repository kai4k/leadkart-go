package command_test

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// Deterministic id factories for the handlers' injected minting: ids count up, so a test can pin them.
var (
	testNewStamp = persontest.SequentialStamps()
	testTokenSeq atomic.Uint64
	testSessSeq  atomic.Uint64
)

func testNewTokenID() refreshtoken.TokenID {
	return refreshtoken.TokenID(fmt.Sprintf("00000000-0000-4000-8000-%012d", testTokenSeq.Add(1)))
}

func testNewSessionID() string {
	return fmt.Sprintf("00000000-0000-4000-9000-%012d", testSessSeq.Add(1))
}

// requirePanics fails unless every builder panics: a constructor must refuse a nil dependency.
func requirePanics(t *testing.T, builds map[string]func()) {
	t.Helper()
	for name, build := range builds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("want a panic on a nil dependency")
				}
			}()
			build()
		})
	}
}

// testNow is the package's shared clock.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)
