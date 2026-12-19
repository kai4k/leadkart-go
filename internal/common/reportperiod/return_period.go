package reportperiod

// returnPeriodLayout is the GST return period "MMYYYY".
const returnPeriodLayout = "012006"

// ReturnPeriod is the GST return period "MMYYYY" (the last month's) of p, which
// must be one calendar month or one financial-year quarter.
func ReturnPeriod(p Period) (fp string, err *Error) {
	quarterStart, quarterEnd, _ := QuarterOf(p.From)
	month := p.From.Day() == 1 && p.To.Equal(p.From.AddDate(0, 1, -1))
	quarter := p.From.Equal(quarterStart) && p.To.Equal(quarterEnd)
	if !month && !quarter {
		return "", &Error{Code: CodeInvalidReturnPeriod}
	}
	return p.To.Format(returnPeriodLayout), nil
}
