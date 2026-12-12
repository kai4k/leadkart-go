package main

import (
	"testing"
	"time"
)

// Every module's repositories join one transactor over the one pool the host hands them.
func TestNewHostDeps_OneTransactorOverThePool(t *testing.T) {
	t.Parallel()
	d := newHostDeps(nil, nil, nil, time.Now)
	if d.Tx == nil {
		t.Fatal("newHostDeps built no transactor")
	}
	if d.Now == nil {
		t.Fatal("newHostDeps dropped the clock")
	}
}
