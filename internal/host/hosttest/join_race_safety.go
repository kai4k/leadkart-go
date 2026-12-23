//go:build integration

package hosttest

import (
	"net/http"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// raceJoins fires POST /users of addr into two companies at the same instant, one with each
// admin token and password, and answers the two responses in that order.
func (f HTTPFixture) RaceJoins(t *testing.T, addr string, tokens, passwords [2]string) [2]HttpResp {
	t.Helper()
	var res [2]HttpResp
	var errs [2]error
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			<-start
			res[i], errs[i] = f.TryDo(t.Context(), http.MethodPost, "/api/v1/users", tokens[i],
				ports.CreateUserRequest{Email: addr, Password: passwords[i], FirstName: "Joining", LastName: "Twice"}, nil)
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("join %d: %v", i, err)
		}
	}
	return res
}
