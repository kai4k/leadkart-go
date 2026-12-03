package command_test

import (
	"errors"
)

// errBoom is the marker error the doubles return so tests assert
// propagation without coupling to a message string.
var errBoom = errors.New("boom")
