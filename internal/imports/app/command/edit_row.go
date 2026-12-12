package command

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// EditRow changes one open row of the company's Import inbox: its payload, at the version the caller
// read (design 2026-12-12 §4.2.3). The edit lands nothing: the row stays open, at the next version, for
// the owning module's retry. May reports whether the caller may import a kind: a row of any other kind
// is not theirs (not found).
type EditRow struct {
	TenantID tenant.ID
	Actor    bulkimport.Actor
	May      func(bulkimport.Kind) bool
	RowID    inbox.ID
	Version  int64
	Payload  json.RawMessage
}

// EditRowHandler edits an inbox row in one tenant transaction.
type EditRowHandler struct {
	uow  pg.TenantUnitOfWork
	rows inbox.Repository
	now  func() time.Time
}

// NewEditRowHandler wires the handler.
func NewEditRowHandler(uow pg.TenantUnitOfWork, rows inbox.Repository, now func() time.Time) EditRowHandler {
	if uow == nil || rows == nil || now == nil {
		panic("imports command: NewEditRowHandler uow, inbox and now required")
	}
	return EditRowHandler{uow: uow, rows: rows, now: now}
}

// Handle edits the row. Imports checks the payload's shape and its key, never the kind's own fields
// (the owning module's retry judges those): a JSON object of strings whose source_key is the row's
// (or, on a keyless row, a key a ledger can hold). Errors: inbox.ErrNotFound, inbox.ErrClosed,
// inbox.ErrVersionConflict, [ErrPayloadInvalid] (a [*PayloadError]) and an *inbox.OpenTwinError (the
// edit repeats another open row).
func (h EditRowHandler) Handle(ctx context.Context, cmd EditRow) error {
	return h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		err := h.rows.UpdateByID(ctx, cmd.TenantID, cmd.RowID, func(r *inbox.Row) (bool, error) {
			if err := mayChange(r, cmd.May, cmd.Version); err != nil {
				return false, err
			}
			if err := onlyStrings(cmd.Payload); err != nil {
				return false, err
			}
			payload, fingerprint, key, err := editedPayload(r, cmd.Payload)
			if err != nil {
				return false, err
			}
			return true, r.Edit(payload, fingerprint, key, h.now())
		})
		if err != nil {
			return fmt.Errorf("edit inbox row: %w", err)
		}
		return nil
	})
}

// onlyStrings refuses a payload that is not one JSON object whose members are all strings (a workbook
// cell is text, so is its edit).
func onlyStrings(raw json.RawMessage) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil || obj == nil || dec.More() {
		return &PayloadError{Field: FieldPayload, Code: bulkimport.CodeInvalid}
	}
	for name, v := range obj {
		if len(v) == 0 || v[0] != '"' {
			if strings.ContainsRune(name, 0) { // an answer never quotes U+0000
				name = FieldPayload
			}
			return &PayloadError{Field: name, Code: bulkimport.CodeInvalid}
		}
	}
	return nil
}
