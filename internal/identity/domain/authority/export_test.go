package authority

import "github.com/leadkart/leadkart-go/internal/common/tenancy"

// Holds reaches the unexported grant check, for the external tests.
func (a Actor) Holds(name string, tenantID tenancy.ID) bool { return a.holds(name, tenantID) }
