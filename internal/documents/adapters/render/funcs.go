package render

import (
	"bytes"
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/leadkart/leadkart-go/internal/common/amountwords"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
)

// funcs are the formats every template uses.
func funcs() template.FuncMap {
	return template.FuncMap{
		"money":     money,
		"words":     words,
		"bps":       bps,
		"month":     month,
		"date":      date,
		"stateName": stateName,
		"inc":       func(i int) int { return i + 1 },
	}
}

// money writes paise as rupees with Indian digit grouping: ₹1,23,456.78.
func money(paise int64) string {
	sign, abs := "", uint64(paise) //nolint:gosec // G115: a negative value is negated below
	if paise < 0 {
		sign, abs = "-", -abs
	}
	rupees := strconv.FormatUint(abs/100, 10)
	if len(rupees) > 3 {
		head, tail := rupees[:len(rupees)-3], rupees[len(rupees)-3:]
		var grouped []string
		for len(head) > 2 {
			grouped = append([]string{head[len(head)-2:]}, grouped...)
			head = head[:len(head)-2]
		}
		rupees = strings.Join(append(append([]string{head}, grouped...), tail), ",")
	}
	return fmt.Sprintf("%s₹%s.%02d", sign, rupees, abs%100)
}

// words spells the amount; a negative amount has no words.
func words(paise int64) string {
	spelled, err := amountwords.Rupees(paise)
	if err != nil {
		return ""
	}
	return spelled
}

// bps writes basis points as a percentage: 1800 is 18%, 250 is 2.5%.
func bps(v int32) string {
	return strconv.FormatFloat(float64(v)/100, 'f', -1, 64) + "%"
}

// month writes "2027-03" as 03/27; anything else is left as it is.
func month(v string) string { return reformat(v, "2006-01", "01/06") }

// date writes "2026-12-17" as 17 Dec 2026; anything else is left as it is.
func date(v string) string { return reformat(v, time.DateOnly, "2 Jan 2006") }

func reformat(v, from, to string) string {
	t, err := time.Parse(from, v)
	if err != nil {
		return v
	}
	return t.Format(to)
}

// stateName names a GST state code; an unknown code is left as it is.
func stateName(code string) string {
	state, err := gststate.ByCode(code)
	if err != nil {
		return code
	}
	return state.Name
}

// upiURI is the pay link a UPI app reads; paise of zero or less leaves the amount to the payer.
func upiURI(upiID, payee string, paise int64, note string) string {
	escape := func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "+", "%20") }
	uri := "upi://pay?pa=" + strings.ReplaceAll(escape(upiID), "%40", "@") + "&pn=" + escape(payee)
	if paise > 0 {
		uri += fmt.Sprintf("&am=%d.%02d", paise/100, paise%100)
	}
	return uri + "&cu=INR&tn=" + escape(note)
}

// UPIQR draws the pay link as a QR code PNG.
//
// arch-test:exported-for-wiring
func UPIQR(upiID, payee string, paise int64, note string) ([]byte, error) {
	code, err := qr.Encode(upiURI(upiID, payee, paise, note), qr.M)
	if err != nil {
		return nil, fmt.Errorf("render: upi qr: %w", err)
	}
	return bytes.Clone(code.PNG()), nil
}
