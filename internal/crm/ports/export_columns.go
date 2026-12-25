package ports

import (
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// The words the web shows for a lead's enums.
var (
	leadStageLabels = map[crmlead.Stage]string{
		crmlead.StageNew: "New", crmlead.StageContacted: "Contacted", crmlead.StageInterested: "Interested",
		crmlead.StageNegotiation: "Negotiation", crmlead.StageConverted: "Converted", crmlead.StageLost: "Lost",
	}
	leadTemperatureLabels = map[crmlead.Temperature]string{
		crmlead.TemperatureHot: "Hot", crmlead.TemperatureWarm: "Warm", crmlead.TemperatureCold: "Cold", crmlead.TemperatureDead: "Dead",
	}
	leadSourceLabels = map[crmlead.Source]string{
		crmlead.SourcePurchased: "Bought from the marketplace", crmlead.SourceManual: "Added by us", crmlead.SourceImported: "Imported from a workbook",
	}
	businessTypeLabels = map[string]string{"ThirdParty": "Third-party"} // the others read as sent
)

// leadExportRow is a lead with its owner's name.
type reminderExportRow struct {
	query.ReminderView
	Assignee string
}

func reminderExportColumns(offsetMinutes int) []tablehttp.Column[reminderExportRow] {
	type row = reminderExportRow
	text := func(key, label string, priority int, value func(row) string) tablehttp.Column[row] {
		return tablehttp.Column[row]{
			ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: tablehttp.KindText, Priority: priority},
			Value:      func(v row) tablehttp.Cell { return tablehttp.Text(value(v)) },
		}
	}
	return []tablehttp.Column[row]{
		text("lead", "Lead", 1, func(v row) string { return v.LeadName }),
		text("mobile", "Mobile", 1, func(v row) string { return strings.TrimPrefix(v.LeadPhoneE164, "+91") }),
		text("city", "City", 3, func(v row) string { return v.LeadCity }),
		text("type", "Type", 2, func(v row) string { return v.Type }),
		{
			ColumnMeta: tablehttp.ColumnMeta{Key: "due", Label: "Due", Kind: tablehttp.KindDate, Priority: 1},
			Value:      func(v row) tablehttp.Cell { return tablehttp.Date(expiry.BusinessDay(v.DueAt, offsetMinutes)) },
		},
		text("due_time", "Due time", 2, func(v row) string {
			return v.DueAt.UTC().Add(time.Duration(offsetMinutes) * time.Minute).Format(time.TimeOnly)
		}),
		text("assignee", "Assigned to", 2, func(v row) string { return v.Assignee }),
		text("notes", "Notes", 3, func(v row) string { return v.Notes }),
	}
}

type leadExportRow struct {
	query.LeadView
	Owner string
}

func leadExportColumns(offsetMinutes int) []tablehttp.Column[leadExportRow] {
	type row = leadExportRow
	text := func(key, label string, priority int, value func(row) string) tablehttp.Column[row] {
		return tablehttp.Column[row]{
			ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: tablehttp.KindText, Priority: priority},
			Value:      func(v row) tablehttp.Cell { return tablehttp.Text(value(v)) },
		}
	}
	date := func(key, label string, priority int, value func(row) time.Time) tablehttp.Column[row] {
		return tablehttp.Column[row]{
			ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: tablehttp.KindDate, Priority: priority},
			Value: func(v row) tablehttp.Cell {
				at := value(v)
				if at.IsZero() {
					return tablehttp.Empty(tablehttp.KindDate)
				}
				return tablehttp.Date(expiry.BusinessDay(at, offsetMinutes))
			},
		}
	}
	return []tablehttp.Column[row]{
		text("name", "Name", 1, func(v row) string { return v.ContactName }),
		// ten digits for an Indian number: a leading "+" would be quoted as a formula in the CSV
		text("mobile", "Mobile", 1, func(v row) string { return strings.TrimPrefix(v.PhoneE164, "+91") }),
		text("city", "City", 2, func(v row) string { return v.City }),
		text("district", "District", 3, func(v row) string { return v.District }),
		text("state", "State", 2, func(v row) string { return v.State }),
		text("pincode", "Pincode", 3, func(v row) string { return v.Pincode }),
		text("business_type", "Business type", 3, func(v row) string {
			if label, ok := businessTypeLabels[v.BusinessType]; ok {
				return label
			}
			return v.BusinessType
		}),
		text("medicine_system", "Medicine system", 3, func(v row) string { return v.MedicineSystem }),
		text("stage", "Stage", 1, func(v row) string { return leadStageLabels[crmlead.Stage(v.Stage)] }),
		text("temperature", "Temperature", 2, func(v row) string { return leadTemperatureLabels[crmlead.Temperature(v.Temperature)] }),
		text("owner", "Owner", 1, func(v row) string { return v.Owner }),
		date("assigned_on", "Assigned on", 3, func(v row) time.Time { return v.AssignedAt }),
		text("gstin", "GSTIN", 3, func(v row) string { return v.GSTIN }),
		text("drug_licence_numbers", "Drug licence numbers", 3, func(v row) string { return v.DrugLicenceNumbers }),
		text("source", "Source", 3, func(v row) string { return leadSourceLabels[crmlead.Source(v.Source)] }),
		date("created_on", "Created on", 2, func(v row) time.Time { return v.CreatedAt }),
		date("converted_on", "Converted on", 3, func(v row) time.Time { return v.ConvertedAt }),
		text("lost_reason", "Lost reason", 3, func(v row) string { return v.LostReason }),
	}
}
