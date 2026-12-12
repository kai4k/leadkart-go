package bulkimporthttp

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

// CommandIDOf is the request's X-Command-Id, or zero when it names none (a commit without one is
// [bulkimport.ErrCommandIDRequired], refused by the kind's command). The idempotency middleware has already
// refused a malformed one (400), so a value that does not parse is simply absent here.
func CommandIDOf(r *http.Request) uuid.UUID {
	id, err := uuid.Parse(r.Header.Get(idempotency.CommandIDHeader))
	if err != nil {
		return uuid.Nil
	}
	return id
}
