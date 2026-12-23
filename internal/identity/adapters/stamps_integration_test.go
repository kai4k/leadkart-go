//go:build integration

package adapters_test

import "github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"

// testNewStamp is the handlers' injected stamp factory: stamps count up, so a test can pin them.
var testNewStamp = persontest.SequentialStamps()
