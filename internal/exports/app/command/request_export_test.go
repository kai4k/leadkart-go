package command_test

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/exports/app/command"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest/exportrequesttest"
)

func TestRequestExportHandler_StoresOnePendingRequestPerAsk(t *testing.T) {
	t.Parallel()
	made := 0
	h := command.NewRequestExportHandler(exportrequesttest.NewFakeRepository(),
		func() exportrequest.ID { made++; return exportrequest.ID(strconv.Itoa(made)) },
		func() time.Time { return time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC) })
	cmd := command.RequestExportCommand{
		TenantID: "company", MembershipID: "member", Claims: []byte(`{}`),
		Spec: exportrequest.Spec{Route: "r", Name: "n", Format: "csv"},
	}
	for range 2 {
		if id, err := h.Handle(t.Context(), cmd); err != nil || id != "1" {
			t.Fatalf("id = %q, err = %v, want the pending one", id, err)
		}
	}
	for i := 1; i < exportrequest.MaxPending; i++ {
		cmd.Spec.Query = strconv.Itoa(i)
		if _, err := h.Handle(t.Context(), cmd); err != nil {
			t.Fatalf("ask %d: %v", i, err)
		}
	}
	cmd.Spec.Query = "one too many"
	if _, err := h.Handle(t.Context(), cmd); !errors.Is(err, exportrequest.ErrPendingLimit) {
		t.Errorf("err = %v, want ErrPendingLimit", err)
	}
}
