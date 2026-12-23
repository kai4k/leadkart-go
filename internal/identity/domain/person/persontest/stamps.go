package persontest

import (
	"encoding/binary"
	"sync/atomic"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// SequentialStamps is the handlers' security-stamp factory for tests: the stamps count up from
// 00000000-0000-7000-8000-000000000001, so a test can pin the one a handler rotated to.
func SequentialStamps() func() person.SecurityStamp {
	var n atomic.Uint64
	return func() person.SecurityStamp { return person.NewSecurityStamp(StampN(n.Add(1))) }
}

// StampN is the UUID of the n-th stamp of [SequentialStamps].
func StampN(n uint64) uuid.UUID {
	id := uuid.UUID{6: 0x70, 8: 0x80}
	binary.BigEndian.PutUint64(id[8:], 0x8000000000000000|n)
	return id
}
