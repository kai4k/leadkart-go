package command_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/commercesettings/commercesettingstest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// fakeSeries answers what the number series printed this year from a fixed value and counts the reads.
type fakeSeries struct {
	issued commercepolicy.IssuedSeries
	err    error
	reads  *int
}

func (f fakeSeries) SeriesThisYear(context.Context, tenant.ID) (commercepolicy.IssuedSeries, error) {
	if f.reads != nil {
		*f.reads++
	}
	return f.issued, f.err
}

// Review I1 / m1: a prefix change is judged against Orders' series; any other patch never reads them.
func TestChangeSettings_ADocPrefixIsJudgedAgainstOrdersSeries(t *testing.T) {
	t.Parallel()
	t.Run("a prefix the invoices printed this year is refused for credit notes", func(t *testing.T) {
		t.Parallel()
		repo := commercesettingstest.NewFakeRepository()
		h := command.NewChangeSettingsHandler(repo, fakeUsage{}, fakeSeries{issued: commercepolicy.IssuedSeries{InvoicePrefixes: []string{"TAX"}}}, now)
		_, err := h.Handle(t.Context(), command.ChangeSettingsCommand{
			TenantID: tenantID, ActorMembershipID: member, MayManage: true, MayManageTax: true, Reason: "rename",
			Changes: patch(t, map[string]any{"doc.credit_note_prefix": "TAX"}),
		})
		if got := commercepolicy.Fields(err)["doc.credit_note_prefix"]; !slices.Equal(got, []string{commercepolicy.CodeDuplicate}) {
			t.Fatalf("err = %v, want duplicate", err)
		}
		if len(repo.DrainedEvents) != 0 {
			t.Fatal("a refused change must store nothing")
		}
	})
	t.Run("a series read failure refuses the change", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("orders down")
		h := command.NewChangeSettingsHandler(commercesettingstest.NewFakeRepository(), fakeUsage{}, fakeSeries{err: boom}, now)
		_, err := h.Handle(t.Context(), command.ChangeSettingsCommand{
			TenantID: tenantID, ActorMembershipID: member, MayManage: true, MayManageTax: true, Reason: "rename",
			Changes: patch(t, map[string]any{"doc.invoice_prefix": "TAX"}),
		})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want the read failure", err)
		}
	})
	t.Run("a patch without a document prefix never reads the series", func(t *testing.T) {
		t.Parallel()
		reads := 0
		h := command.NewChangeSettingsHandler(commercesettingstest.NewFakeRepository(), fakeUsage{}, fakeSeries{reads: &reads}, now)
		if _, err := h.Handle(t.Context(), command.ChangeSettingsCommand{
			TenantID: tenantID, ActorMembershipID: member, MayManage: true,
			Changes: patch(t, map[string]any{"expiry.stop_months_before": 4}),
		}); err != nil {
			t.Fatal(err)
		}
		if reads != 0 {
			t.Fatalf("series reads = %d, want 0", reads)
		}
	})
}
