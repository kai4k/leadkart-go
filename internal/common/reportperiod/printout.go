package reportperiod

import "time"

// PrintColumn is a column of a printed report; a number is set to the right.
type PrintColumn struct {
	Label  string
	Number bool
}

// Printout is a report's table, already formatted, as its PDF prints it.
type Printout struct {
	Title    string
	From, To time.Time
	Columns  []PrintColumn
	Rows     [][]string
	Totals   []string
}
