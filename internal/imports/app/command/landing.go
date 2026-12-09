package command

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// canonicalPayload re-encodes a held row's payload canonically (one JSON object, members sorted, no
// spacing, numbers kept as sent, U+0000 removed) and answers it with its fingerprint, the SHA-256 of that encoding:
// twins in the inbox are rows of the same kind, key and fingerprint. Anything but one JSON object is
// [inbox.ErrInvalid].
func canonicalPayload(payload json.RawMessage) (canon, fingerprint []byte, err error) {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil || dec.More() {
		return nil, nil, fmt.Errorf("%w: the payload is one JSON object", inbox.ErrInvalid)
	}
	bulkimport.WithoutNUL(obj) // no jsonb value holds U+0000: the kind noted the members (bulkimport.HeldPayload)
	canon, err = json.Marshal(obj)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: payload: %w", inbox.ErrInvalid, err)
	}
	sum := sha256.Sum256(canon)
	return canon, sum[:], nil
}

// inboxReasons is the contract's reasons in the inbox's words.
func inboxReasons(rs []bulkimport.Reason) []inbox.Reason {
	if rs == nil {
		return nil
	}
	out := make([]inbox.Reason, len(rs))
	for i, r := range rs {
		out[i] = inbox.Reason{Code: r.Code, Field: r.Field, Ref: inboxRef(r.Ref), RecordID: r.RecordID}
	}
	return out
}

// inboxRef is the contract's row reference in the inbox's words.
func inboxRef(ref *bulkimport.Ref) *inbox.Ref {
	if ref == nil {
		return nil
	}
	return &inbox.Ref{Kind: string(ref.Kind), SourceKey: ref.SourceKey}
}
