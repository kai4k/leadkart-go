package httpanswer

import (
	"encoding/json"
	"net/http"
)

// Problem is the RFC 9457 problem body every module answers an error with, in the shape the
// web parses: type, title and status per the RFC, detail the human text, and the two
// LeadKart members error (the machine code) and message (the same human text).
type Problem struct {
	Type    string `json:"type"`
	Title   string `json:"title"`
	Status  int    `json:"status"`
	Detail  string `json:"detail,omitzero"`
	Error   string `json:"error"`
	Message string `json:"message,omitzero"`
}

// problemTypeBase prefixes the error code to form the problem type URI.
const problemTypeBase = "https://leadkart.api/errors/"

// WriteJSON writes body as JSON with status.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// WriteProblem writes the problem body of code with status; message is the human text
// (empty leaves detail and message out).
func WriteProblem(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, Problem{
		Type: problemTypeBase + code, Title: http.StatusText(status), Status: status,
		Detail: message, Error: code, Message: message,
	})
}
