package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// GSTRates reads the company's active GST rates, in basis points, and the company policy version they
// were read at: 0 is a company whose settings are not seeded yet (client.Client).
type GSTRates interface {
	ActiveGSTRates(ctx context.Context) (rates []int, policyVersion int64, err error)
}

// ErrSettingsNotReady is a commit refused because the company's settings are not seeded yet.
var ErrSettingsNotReady = errors.New("the company's settings are still being set up (no GST rates yet): run again in a minute")

// memberGSTPercent is the Products sheet's GST % member.
const memberGSTPercent = "gst_percent"

// gstCheck reads the company's GST rates when the workbook's products name a GST %.
//
// A company at policy version 0 is not seeded yet (every company starts at version 1 with the GST 2.0
// rates): a commit is then refused with [ErrSettingsNotReady] (each such product would land
// incomplete, and a re-run answers it already there); a dry run goes on with a warning.
//
// Otherwise the warning names each GST % the company has no active rate for (such a product lands
// incomplete, its GST % noted gst_rate_not_active): the percents the workbook uses and the ones the
// company lacks, with their rows. "" when every percent has its rate, or no product names one. A cell
// that is not a percent is the server's note, not this warning. A failed read is a warning too: the
// run goes on.
func gstCheck(ctx context.Context, rates GSTRates, runs []*sheetRun, dryRun bool) (warning string, refusal error) {
	if rates == nil {
		return "", nil
	}
	used := map[int]int{} // bps → rows
	for _, s := range runs {
		if s.data.Sheet.Kind != string(bulkimport.KindProducts) || s.data.Refused != "" {
			continue
		}
		for _, r := range s.data.Rows {
			if bps, ok := bulkimport.ParseRupees(strings.TrimSpace(r.Members[memberGSTPercent])); ok && bps >= 0 {
				used[int(bps)]++
			}
		}
	}
	if len(used) == 0 {
		return "", nil
	}
	active, version, err := rates.ActiveGSTRates(ctx)
	if err != nil {
		return fmt.Sprintf("warning: could not read the company's GST rates (%v): check that it has a rate for each GST %% the products use", err), nil
	}
	if version == 0 {
		if !dryRun {
			return "", ErrSettingsNotReady
		}
		return "warning: the company's settings are still being set up (no GST rates yet): a commit now is refused, run it again in a minute", nil
	}
	var all, missing []string
	for _, bps := range slices.Sorted(maps.Keys(used)) {
		all = append(all, percent(bps))
		if !slices.Contains(active, bps) {
			missing = append(missing, fmt.Sprintf("%s (%s)", percent(bps), rowsText(used[bps])))
		}
	}
	if len(missing) == 0 {
		return "", nil
	}
	return fmt.Sprintf("warning: the workbook's products use GST %% %s; the company has no active GST rate for %s: those products land incomplete until each gets a GST %% the company has",
		strings.Join(all, ", "), strings.Join(missing, ", ")), nil
}

// percent is bps as a percent: 1800 is "18", 250 "2.5".
func percent(bps int) string { return strconv.FormatFloat(float64(bps)/100, 'f', -1, 64) }

// rowsText is "1 row" or "n rows".
func rowsText(n int) string {
	if n == 1 {
		return "1 row"
	}
	return strconv.Itoa(n) + " rows"
}
