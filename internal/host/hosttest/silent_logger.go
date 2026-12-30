package hosttest

import (
	"io"
	"log/slog"
)

// SilentLogger discards log output so test runs stay quiet.
func SilentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
