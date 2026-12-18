package idempotency

import (
	"strings"

	"github.com/google/uuid"
)

// derivedNamespace is the namespace every [DerivedID] is derived in.
var derivedNamespace = uuid.MustParse("3b9d6c1e-7f42-5a08-9c53-1e6a4d8f2b70") //nolint:gochecknoglobals // read-only

// DerivedID is the id of a record a call creates, derived from what the call is: a purpose (what is created) and
// the parts that tell one record of the call from another (a lead id, the call's X-Command-Id). The same call
// repeated after a failure, or twice at once, derives the same id, so the record's primary key refuses the second
// instead of the call making it twice. Handlers use it where they must not mint a random id (the ids arch gate).
func DerivedID(purpose string, parts ...string) string {
	return uuid.NewSHA1(derivedNamespace, []byte(purpose+"\x00"+strings.Join(parts, "\x00"))).String()
}
