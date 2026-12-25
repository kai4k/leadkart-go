//go:build integration

// arch-test:no-timeout-needed — shared pgtest server, bounded by the package's go test timeout.

package adapters_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/analytics/adapters"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

var sharedPG *pgtest.Container //nolint:gochecknoglobals // one per test binary

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

// ListByWindow leaves old history behind, so a fold over what it loads must answer exactly what a
// fold over every fact does.
func TestFactStore_ListByWindow_CountsAsTheWholeHistoryWould(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	store := adapters.NewFactStore(pool, pg.NewTransactor(pool))

	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	today := to.AddDate(0, 1, 0)
	const offset = 330

	ids := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = uuid.NewString()
		}
		return out
	}
	members, orders, leads, reminders := ids(4), ids(150), ids(100), ids(100)

	orderKinds := []activity.Kind{
		activity.KindOrderBooked, activity.KindOrderReopened, activity.KindOrderCancelled, activity.KindInvoice,
		activity.KindCreditNote, activity.KindReceipt, activity.KindReceiptCancelled, activity.KindChequePaid,
		activity.KindChequeReturned, activity.KindOrderPacked,
	}
	leadKinds := []activity.Kind{activity.KindCall, activity.KindStageTouch, activity.KindAssigned, activity.KindConverted, activity.KindQuotation}
	reminderKinds := []activity.Kind{
		activity.KindReminder, activity.KindReminderReassigned, activity.KindReminderRescheduled,
		activity.KindReminderDone, activity.KindReminderCancelled, activity.KindTaskDone,
	}

	var total activity.Counts
	dropped := 0
	for seed := range uint64(5) {
		r := rand.New(rand.NewPCG(seed, 1))
		tenant := tenancy.ID(uuid.NewString())
		seen := map[string]bool{}
		var all []activity.Fact
		add := func(f activity.Fact) {
			// a year of history either side of a one-month window
			f.At = from.Add(time.Duration(r.IntN(24*200)-24*150) * time.Hour)
			f.MemberID = members[r.IntN(len(members))]
			f.Amount = int64(r.IntN(1000) + 1)
			if f.Kind == activity.KindCall {
				f.Detail = "connected"
			}
			if k := string(f.Kind) + f.Key; !seen[k] {
				seen[k] = true
				all = append(all, f)
			}
		}
		for range 900 {
			// an order belongs to one customer lead; a key is shared by a record and what undoes it
			o, n := r.IntN(len(orders)), r.IntN(3)
			add(activity.Fact{Kind: orderKinds[r.IntN(len(orderKinds))], Key: fmt.Sprint(o, n), RefID: orders[o], PartyID: leads[o%len(leads)]})
			l := leads[r.IntN(len(leads))]
			add(activity.Fact{Kind: leadKinds[r.IntN(len(leadKinds))], Key: uuid.NewString(), RefID: l, PartyID: l})
			if r.IntN(2) == 0 {
				m := r.IntN(len(reminders))
				add(activity.Fact{Kind: reminderKinds[r.IntN(len(reminderKinds))], Key: fmt.Sprint(m, n), RefID: reminders[m]})
			}
		}
		if err := store.AddMany(t.Context(), tenant, all); err != nil {
			t.Fatalf("AddMany: %v", err)
		}
		loaded, err := store.ListByWindow(t.Context(), tenant, expiry.DayStart(from, offset), expiry.DayStart(to, offset))
		if err != nil {
			t.Fatalf("ListByWindow: %v", err)
		}
		dropped += len(all) - len(loaded)

		want := activity.Tally(all, offset, from, to, today)
		if diff := cmp.Diff(want, activity.Tally(loaded, offset, from, to, today)); diff != "" {
			t.Fatalf("seed %d: counts differ (-all +loaded):\n%s", seed, diff)
		}
		for _, d := range want {
			total.Merge(d.Counts)
		}
	}
	v := reflect.ValueOf(total)
	for i := range v.NumField() {
		if v.Field(i).Int() == 0 {
			t.Errorf("the data never counted %s", v.Type().Field(i).Name)
		}
	}
	if dropped == 0 {
		t.Error("nothing was left behind: the load is not bounded")
	}
}
