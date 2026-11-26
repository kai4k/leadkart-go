package httpanswer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

type thing struct {
	ID string `json:"id"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

var errBoom = errors.New("boom")

// TestMutation pins the one rule every module's write answer follows (ADR
// 0074): the GET-identical resource only when the caller passes the GET's own
// gate; a committed write never answers an error because the follow-up read
// failed; a refused command is mapped, never answered with the resource.
func TestMutation(t *testing.T) {
	t.Parallel()

	read := func(context.Context) (thing, error) { return thing{ID: "x"}, nil }
	allow := func(context.Context) bool { return true }
	deny := func(context.Context) bool { return false }
	failRead := func(context.Context) (thing, error) { return thing{}, errBoom }
	hiddenRead := func(context.Context) (thing, error) { return thing{}, errHidden }

	tests := []struct {
		name       string
		m          httpanswer.Mutation[thing]
		wantStatus int
		wantBody   string
		wantMapped bool
		wantLog    string
	}{
		{"ok 200 body equals the read", httpanswer.Mutation[thing]{Status: http.StatusOK, MayRead: allow, Read: read}, 200, `{"id":"x"}` + "\n", false, ""},
		{"nil gate means readable", httpanswer.Mutation[thing]{Status: http.StatusOK, Read: read}, 200, `{"id":"x"}` + "\n", false, ""},
		{"ok 201 create body equals the read", httpanswer.Mutation[thing]{Status: http.StatusCreated, CreatedID: "n", MayRead: allow, Read: read}, 201, `{"id":"x"}` + "\n", false, ""},
		{"writer without read gate: 204", httpanswer.Mutation[thing]{Status: http.StatusOK, MayRead: deny, Read: read}, 204, "", false, ""},
		{"writer without read gate on create: 201 with id", httpanswer.Mutation[thing]{Status: http.StatusCreated, CreatedID: "n", MayRead: deny, Read: read}, 201, `{"id":"n"}` + "\n", false, ""},
		{"read fails after commit: 204 + ERROR log", httpanswer.Mutation[thing]{Status: http.StatusOK, MayRead: allow, Read: failRead}, 204, "", false, "ERROR"},
		{"read fails after commit on create: 201 with id + ERROR log", httpanswer.Mutation[thing]{Status: http.StatusCreated, CreatedID: "n", MayRead: allow, Read: failRead}, 201, `{"id":"n"}` + "\n", false, "ERROR"},
		{"hidden by the read's own visibility rule: 204, not an error", httpanswer.Mutation[thing]{Status: http.StatusOK, MayRead: allow, Read: hiddenRead, Hidden: func(err error) bool { return errors.Is(err, errHidden) }}, 204, "", false, ""},
		{"command refused: mapped, resource never read", httpanswer.Mutation[thing]{Status: http.StatusOK, Err: errBoom, MayRead: allow, Read: func(context.Context) (thing, error) { t.Error("read ran after a refused write"); return thing{}, nil }}, 0, "", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logBuf bytes.Buffer
			tt.m.Log = slog.New(slog.NewTextHandler(&logBuf, nil))
			tt.m.What = "read thing after write"
			tt.m.WriteJSON = writeJSON
			mapped := false
			tt.m.MapErr = func(w http.ResponseWriter, _ error) { mapped = true; w.WriteHeader(http.StatusConflict) }

			rec := httptest.NewRecorder()
			httpanswer.Answer(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody), tt.m)

			if mapped != tt.wantMapped {
				t.Fatalf("mapped = %v, want %v", mapped, tt.wantMapped)
			}
			if tt.wantMapped {
				if rec.Code != http.StatusConflict {
					t.Fatalf("status = %d, want the mapper's 409", rec.Code)
				}
				return
			}
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if rec.Body.String() != tt.wantBody {
				t.Fatalf("body = %q, want %q", rec.Body.String(), tt.wantBody)
			}
			if tt.wantLog == "" && bytes.Contains(logBuf.Bytes(), []byte("level=ERROR")) {
				t.Fatalf("unexpected ERROR log: %s", logBuf.String())
			}
			if tt.wantLog != "" && !bytes.Contains(logBuf.Bytes(), []byte("level="+tt.wantLog)) {
				t.Fatalf("log = %q, want a %s line", logBuf.String(), tt.wantLog)
			}
		})
	}
}

var errHidden = errors.New("hidden")
