package hosttest

import (
	"time"
)

type AllowEveryChunk struct{}

func (AllowEveryChunk) Allow(string) (bool, time.Duration) { return true, 0 }
