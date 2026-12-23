//go:build !integration

package ports_test

import "testing"

func runTests(m *testing.M) int { return m.Run() }
