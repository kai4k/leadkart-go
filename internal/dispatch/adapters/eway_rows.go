package adapters

import (
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// ewayBillOf reads the note's recorded e-way bill; nil when the row has none. The table's CHECK keeps a recorded bill
// whole.
func ewayBillOf(row db.DispatchConsignmentNote) *consignmentnote.EwayBill {
	if row.EwayBillNumber == nil {
		return nil
	}
	return &consignmentnote.EwayBill{
		Number: *row.EwayBillNumber, Date: row.EwayBillDate.Time, ValidUntil: row.EwayValidUntil.Time,
		VehicleNumber: deref(row.VehicleNumber), TransporterID: deref(row.TransporterID), TransporterName: deref(row.TransporterName),
		RecordedAt: pgconv.TimeFromPg(row.EwayRecordedAt), RecordedBy: memberid.ID(optionalUUIDString(row.EwayRecordedBy)),
	}
}

// deref reads a nullable column, NULL as its zero value.
func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

// setEwayParams binds the bill's columns; no bill leaves them all NULL.
func setEwayParams(p *db.UpdateConsignmentNoteStateParams, b *consignmentnote.EwayBill) error {
	if b == nil {
		return nil
	}
	by, err := pgconv.ParseUUID("e-way bill recorded by", b.RecordedBy.String())
	if err != nil {
		return fmt.Errorf("consignment note repo: %w", err)
	}
	optional := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	p.EwayBillNumber, p.EwayBillDate, p.EwayValidUntil = &b.Number, pgconv.PgDate(b.Date), pgconv.PgDate(b.ValidUntil)
	p.VehicleNumber, p.TransporterID, p.TransporterName = optional(b.VehicleNumber), optional(b.TransporterID), optional(b.TransporterName)
	p.EwayRecordedAt, p.EwayRecordedBy = pgconv.PgRequiredTimestamp(b.RecordedAt), by
	return nil
}
