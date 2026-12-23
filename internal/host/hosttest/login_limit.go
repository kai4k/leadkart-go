//go:build integration

package hosttest

import (
	"github.com/leadkart/leadkart-go/internal/common/config"
)

// generousCreateUser is the add-member budget of a test whose setup adds dozens of members as one
// owner; the production budget is TestHTTP_CreateUser_TheBudgetIsTheActingPersons's.
var GenerousCreateUser = config.RouteLimit{PerMinute: 60000, Burst: 1000}
