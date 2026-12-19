package ports

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/csvsafe"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

// The ITC-04 tables a CSV export carries, one table per file (the shape of the CBIC offline tool's sheets).
// Tables 5B (sent from one job worker to another) and 5C (supplied from the job worker's premises) are out
// of scope: LeadKart records neither movement.
const (
	itc04Table4  = "4"
	itc04Table5A = "5A"
)

// itc04Table4Header is ITC-04 table 4: inputs and capital goods sent to a job worker.
var itc04Table4Header = []string{"GSTIN of Job Worker", "State (if Job Worker unregistered)", "Challan Number", "Challan Date",
	"Types of Goods", "Description of Goods", "UQC", "Quantity", "Taxable Value", "Integrated Tax Rate (%)",
	"Central Tax Rate (%)", "State/UT Tax Rate (%)", "Cess"}

// itc04Table5AHeader is ITC-04 table 5A: inputs and capital goods received back from a job worker.
var itc04Table5AHeader = []string{"GSTIN of Job Worker", "State (if Job Worker unregistered)", "Original Challan Number",
	"Original Challan Date", "Challan Number (issued by Job Worker)", "Challan Date (issued by Job Worker)",
	"Nature of Job Work done", "Description of Goods", "UQC", "Quantity", "Losses & Wastes UQC", "Losses & Wastes Quantity"}

// writeItc04CSV writes one ITC-04 table as the offline tool reads it: values in rupees with two
// decimals, dates as dd-mm-yyyy, the state only for an unregistered job worker, and every text cell
// neutralised against formula injection (common/csvsafe). It answers the data rows written.
// Unlike a list export it deliberately starts with no byte-order mark: the portal's offline tool reads it.
func writeItc04CSV(w io.Writer, d Itc04Dto, table string) (int, error) {
	cw := csv.NewWriter(w)
	header, rows := itc04Table(d, table)
	if err := cw.Write(header); err != nil {
		return 0, fmt.Errorf("itc-04 header: %w", err)
	}
	for i, row := range rows {
		if err := cw.Write(csvsafe.Row(row...)); err != nil {
			return i, fmt.Errorf("itc-04 row: %w", err)
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return len(rows), fmt.Errorf("itc-04 flush: %w", err)
	}
	return len(rows), nil
}

// itc04Table is the header and the rows of one table.
func itc04Table(d Itc04Dto, table string) (header []string, rows [][]string) {
	if table == itc04Table4 {
		for _, x := range d.Sent {
			rows = append(rows, []string{x.GSTIN, unregisteredState(x.GSTIN, x.StateCode), x.ChallanNo, portalDate(x.ChallanDate),
				goodsTypeLabel(x.GoodsType), x.Description, x.UQC, strconv.FormatInt(x.Qty, 10), rupees(x.ValuePaise),
				ratePercent(x.IGSTBps), ratePercent(x.CGSTBps), ratePercent(x.SGSTBps), ratePercent(x.CessBps)})
		}
		return itc04Table4Header, rows
	}
	for _, x := range d.Received {
		rows = append(rows, []string{x.GSTIN, unregisteredState(x.GSTIN, x.StateCode), x.ChallanNo, portalDate(x.ChallanDate),
			x.ReceiptRef, portalDate(x.JobWorkerChallanDate), x.NatureOfJobWork, x.Description, x.UQC,
			strconv.FormatInt(x.QtyReturned+x.QtyConsumed, 10), lossUQC(x.UQC, x.QtyLost), strconv.FormatInt(x.QtyLost, 10)})
	}
	return itc04Table5AHeader, rows
}

// rupees renders paise as rupees with two decimals ("1234.50").
func rupees(paise int64) string { return tablehttp.Money(paise).CSV() }

// ratePercent renders a rate in basis points as a percentage ("6", "2.5").
func ratePercent(bps int) string { return tablehttp.Rate(bps).CSV() }

// portalDateLayout is the GST portal's date: dd-mm-yyyy.
const portalDateLayout = "02-01-2006"

// portalDate renders an ISO date ("2026-11-30") as the portal's dd-mm-yyyy; "" stays "".
func portalDate(iso string) string {
	d, err := time.Parse(time.DateOnly, iso)
	if err != nil {
		return ""
	}
	return d.Format(portalDateLayout)
}

// unregisteredState is the state column: filled only when the job worker has no GSTIN.
func unregisteredState(gstin, state string) string {
	if gstin != "" {
		return ""
	}
	return state
}

func goodsTypeLabel(t string) string {
	if t == "capital_goods" {
		return "Capital Goods"
	}
	return "Inputs"
}

// lossUQC is the unit of the losses, present only when there are losses.
func lossUQC(uqc string, lost int64) string {
	if lost == 0 {
		return ""
	}
	return uqc
}
