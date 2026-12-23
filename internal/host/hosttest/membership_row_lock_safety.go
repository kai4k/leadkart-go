//go:build integration

package hosttest

import (
	"testing"
)

// sendInBackground sends the request on its own goroutine (it waits behind a
// held row lock while the test proves it queued). The answer is in *resp once
// done closes.
func (f HTTPFixture) SendInBackground(t *testing.T, method, path, token string, body any) (resp *HttpResp, done <-chan struct{}) {
	t.Helper()
	return f.SendInBackgroundWith(t, method, path, token, body, nil)
}

// sendInBackgroundWith is sendInBackground with request headers (an operator's scope).
func (f HTTPFixture) SendInBackgroundWith(t *testing.T, method, path, token string, body any, headers map[string]string) (resp *HttpResp, done <-chan struct{}) {
	t.Helper()
	resp = new(HttpResp)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		r, err := f.TryDo(t.Context(), method, path, token, body, headers)
		if err != nil {
			t.Errorf("%s %s: %v", method, path, err)
			return
		}
		*resp = r
	}()
	return resp, finished
}
