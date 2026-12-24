//go:build integration

package hosttest

import (
	"fmt"
	"sync/atomic"
)

// phoneSeq makes every seeded lead's phone its own: a company's hand-entered leads may not share one.
var phoneSeq atomic.Int64

func UniquePhone() string {
	return fmt.Sprintf("+9198%08d", phoneSeq.Add(1))
}
