package hosttest

import (
	"time"
)

// AllowEveryChunk is a rate limiter that admits every chunk.
type AllowEveryChunk struct{}

// Allow always admits.
func (AllowEveryChunk) Allow(string) (bool, time.Duration) { return true, 0 }
