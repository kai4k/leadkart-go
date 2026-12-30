package adapters

import (
	"bytes"
	"fmt"
	"net/url"
	"strings"

	"rsc.io/qr"
)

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
		return nil, fmt.Errorf("upi qr: %w", err)
	}
	return bytes.Clone(code.PNG()), nil
}
