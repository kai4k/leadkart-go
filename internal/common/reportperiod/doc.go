// Package reportperiod is the period of a report or a return: the dates a
// caller asks for, the Indian financial year and quarter, and the caps a report
// is held to (ADR 0092). Every date is a business day (date-only, midnight
// UTC); a caller turns an instant into one with expiry.BusinessDay.
package reportperiod
