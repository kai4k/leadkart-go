package run

import (
	"fmt"
	"strings"

	"github.com/xuri/excelize/v2"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// resultColumns are the columns the result workbook adds after each sheet's own.
var resultColumns = []string{"LeadKart state", "Reasons", "Missing fields", "Notes from LeadKart", "Importer warnings", "LeadKart id"}

// sourceRowColumn leads each result row: the row's number in the source sheet, which the importer's
// warnings name (Batches!H2) and which blank source rows make differ from the result's own.
const sourceRowColumn = "Source row"

// stateLabels are the states as the result workbook and the summary lines write them.
var stateLabels = map[bulkimport.State]string{
	bulkimport.StateCreated:      "created",
	bulkimport.StateIncomplete:   "incomplete",
	bulkimport.StateAlreadyThere: "already there",
	bulkimport.StateToFix:        "to fix",
}

// writeResult writes the result workbook at path. Per sheet: a title row (a dry run says so), the
// header, then each source row as read, led by its row number in the workbook and followed by the
// row's state, reasons, missing fields, Go's notes, the importer's warnings and the record's id.
func writeResult(path string, runs []*sheetRun, fileName string, dryRun bool) error {
	title := "LeadKart import of " + fileName + ": what each row became"
	if dryRun {
		title = "DRY RUN of " + fileName + ": nothing was written; each row shows what an import would do"
	}
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	for i, s := range runs {
		name := s.data.Sheet.Name
		if i == 0 {
			if err := f.SetSheetName("Sheet1", name); err != nil {
				return fmt.Errorf("result workbook: %w", err)
			}
		} else if _, err := f.NewSheet(name); err != nil {
			return fmt.Errorf("result workbook: %w", err)
		}
		if err := writeResultSheet(f, s, title); err != nil {
			return fmt.Errorf("result workbook, %s: %w", name, err)
		}
	}
	if err := f.SaveAs(path); err != nil {
		return fmt.Errorf("result workbook: %w", err)
	}
	return nil
}

func writeResultSheet(f *excelize.File, s *sheetRun, title string) error {
	sw, err := f.NewStreamWriter(s.data.Sheet.Name)
	if err != nil {
		return err
	}
	if err := sw.SetRow("A1", []any{title}); err != nil {
		return err
	}
	headers := make([]any, 0, 1+len(s.data.Headers)+len(resultColumns))
	headers = append(headers, sourceRowColumn)
	for _, h := range s.data.Headers {
		headers = append(headers, h)
	}
	for _, h := range resultColumns {
		headers = append(headers, h)
	}
	if err := sw.SetRow("A2", headers); err != nil {
		return err
	}
	for i, row := range s.data.Rows {
		cells := make([]any, 0, len(headers))
		cells = append(cells, row.Number)
		for _, h := range s.data.Headers {
			cells = append(cells, row.Cells[h])
		}
		warnings := row.Warnings
		if s.data.Refused != "" {
			warnings = append([]string{"sheet refused: " + s.data.Refused}, warnings...)
		}
		o := s.outcomes[i]
		cells = append(cells, stateLabels[o.State], reasonsText(o), missingText(o), notesText(o), strings.Join(warnings, "; "), o.ID)
		ref, err := excelize.CoordinatesToCellName(1, i+3)
		if err != nil {
			return err
		}
		if err := sw.SetRow(ref, cells); err != nil {
			return err
		}
	}
	return sw.Flush()
}

func reasonsText(o client.Landed) string {
	parts := make([]string, 0, len(o.Reasons))
	for _, r := range o.Reasons {
		s := r.Code
		if r.Field != "" {
			s = r.Field + ": " + s
		}
		if r.Ref != nil {
			s += " (" + string(r.Ref.Kind) + " " + r.Ref.SourceKey + ")"
		}
		if r.RecordID != "" {
			s += " (record " + r.RecordID + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

func missingText(o client.Landed) string {
	parts := make([]string, 0, len(o.MissingFields))
	for _, g := range o.MissingFields {
		s := g.Field
		if len(g.Blocks) > 0 {
			blocks := make([]string, 0, len(g.Blocks))
			for _, b := range g.Blocks {
				blocks = append(blocks, string(b))
			}
			s += " (blocks " + strings.Join(blocks, ", ") + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

func notesText(o client.Landed) string {
	parts := make([]string, 0, len(o.Notes))
	for _, n := range o.Notes {
		s := n.Field + ": " + n.Code
		if n.Original != "" {
			s += fmt.Sprintf(" (was %q)", n.Original)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}
