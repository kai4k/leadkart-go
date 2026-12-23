//go:build integration

package hosttest

import (
	"encoding/json"
)

func JsonHasError(body []byte, code string) bool {
	var e struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &e) == nil && e.Error == code
}
