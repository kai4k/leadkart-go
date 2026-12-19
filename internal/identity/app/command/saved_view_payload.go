package command

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
)

// viewDocument is the one payload shape. url values are the list's own URL parameters.
type viewDocument struct {
	V       int                  `json:"v"`
	URL     map[string]stringSet `json:"url,omitzero"`
	Page    map[string]stringSet `json:"page,omitzero"`
	Sort    string               `json:"sort,omitempty"`
	Layout  string               `json:"layout"`
	Columns []string             `json:"columns,omitzero"`
}

// stringSet is a JSON string or array of strings, written back in the form it was sent.
type stringSet struct {
	values []string
	single bool
}

func (s *stringSet) UnmarshalJSON(b []byte) error {
	var one *string
	if err := json.Unmarshal(b, &one); err == nil {
		if one == nil {
			return errors.New("null is not a value")
		}
		s.values, s.single = []string{*one}, true
		return nil
	}
	var many []*string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	s.values, s.single = make([]string, 0, len(many)), false
	for _, v := range many {
		if v == nil {
			return errors.New("null is not a value")
		}
		s.values = append(s.values, *v)
	}
	return nil
}

func (s stringSet) MarshalJSON() ([]byte, error) {
	if s.single {
		return json.Marshal(s.values[0])
	}
	return json.Marshal(s.values)
}

// decodeViewPayload reads one strict document and re-encodes it, which is what gets stored.
// The rules on its values are the domain's.
func decodeViewPayload(raw []byte) (savedview.Payload, error) {
	if len(raw) > savedview.MaxPayloadBytes {
		return savedview.Payload{}, savedview.ErrPayloadTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc viewDocument
	if err := dec.Decode(&doc); err != nil {
		return savedview.Payload{}, savedview.ErrInvalidPayload
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return savedview.Payload{}, savedview.ErrInvalidPayload
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return savedview.Payload{}, savedview.ErrInvalidPayload
	}
	return savedview.Payload{
		Version: doc.V, Layout: doc.Layout, Sort: doc.Sort, URL: valuesOf(doc.URL),
		Page: valuesOf(doc.Page), Columns: doc.Columns, JSON: out,
	}, nil
}

func valuesOf(sets map[string]stringSet) map[string][]string {
	out := make(map[string][]string, len(sets))
	for key, set := range sets {
		out[key] = set.values
	}
	return out
}
