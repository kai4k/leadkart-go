// Package impersonationrefusal is the one way to say an impersonation session may not do
// something: a command or domain rule returns [Err], and httpanswer.WriteImpersonationRefused
// answers it. TestArch_ImpersonationRefusalsAreOnTheRoutePolicy holds every route behind which
// either is used to the route policy.
package impersonationrefusal

import "github.com/leadkart/leadkart-go/internal/common/errs"

// Err refuses an impersonation session. It is never held in a package variable.
var Err = errs.New(errs.KindPermissionDenied, "impersonation", "not available during an impersonation session")
