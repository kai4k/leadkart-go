package architecture_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
)

// CRM's calls-by-hour report and Analytics' rep activity must call the same calls connected.
//
// arch-test:no-negative-fixture (compares two functions' results; there is no source tree to plant)
func TestArch_ConnectedCallOutcomesAgree(t *testing.T) {
	t.Parallel()
	for _, o := range []calllog.Outcome{
		calllog.OutcomeConnected, calllog.OutcomeNoAnswer, calllog.OutcomeBusy, calllog.OutcomeWrongNumber, calllog.OutcomeNotInterested,
		calllog.OutcomeInterested, calllog.OutcomeCallbackRequested, calllog.OutcomeConverted, calllog.OutcomeOther,
	} {
		require.Equal(t, activity.IsConnected(o.String()), o.Connected(), o)
	}
}
