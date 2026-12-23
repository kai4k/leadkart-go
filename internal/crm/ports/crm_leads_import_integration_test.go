//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the forwarder stops with the test.
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox forwarder on the real clock.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// The leads import on the wired stack: a dry run and its commit answer alike, the leads land at their stage and
// show under ?source=imported (which no longer reads only the customers), the row's note and next follow-up
// become a note and a reminder after the chunk, a row held for a clash reaches the Import inbox, the same
// X-Command-Id replays the stored answer and writes nothing twice, and a rerun finds every key there.
func TestHTTP_LeadsImport_DryRunCommitNextStepHeldRowAndReplay(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	rows := []crmcommand.ImportLeadRow{
		{Key: "L1", Name: "Asha Pharma", Phone: "9829011111", Pincode: "302001", AddressLine1: "Shop 4", State: "Rajasthan", Stage: "Interested",
			Temperature: "Hot", OwnerEmail: r.Owner.Email, Notes: "met at the Jaipur fair", NextFollowUp: "2027-01-05"},
		{Key: "L2", Name: "Gone Pharma", Phone: "9829022222", Stage: "lost", NextFollowUp: "2027-01-06"},
		{Key: "L3", Name: "Twin Pharma", Phone: "98290 11111"},
		{Key: "L4", Name: "Bad Stage", Stage: "won"},
	}
	want := []bulkimport.State{"created", "incomplete", "to_fix", "to_fix"}
	dry, res := r.ImportLeads(t, rows...)
	for i, w := range want {
		if dry[i].State != w || res[i].State != w {
			t.Fatalf("row %d: dry %s, commit %s, want %s", i, dry[i].State, res[i].State, w)
		}
	}
	if res[0].AssigneeMembershipID != r.Owner.MembershipID || dry[0].AssigneeMembershipID != r.Owner.MembershipID {
		t.Fatalf("L1 owner = dry %q / commit %q, want the admin", dry[0].AssigneeMembershipID, res[0].AssigneeMembershipID)
	}

	// ?source=imported lists the leads whatever their stage
	list := r.F.Do(t, http.MethodGet, "/api/v1/crm/leads?source=imported&page_size=50", r.Owner.AccessToken, nil)
	r.F.WantStatus(t, "list imported", list, http.StatusOK)
	var page struct {
		Items []struct {
			ID    string `json:"id"`
			Stage string `json:"stage"`
		} `json:"items"`
	}
	if err := json.Unmarshal(list.Body, &page); err != nil {
		t.Fatal(err)
	}
	stages := map[string]string{}
	for _, it := range page.Items {
		stages[it.ID] = it.Stage
	}
	if stages[res[0].ID] != "interested" || stages[res[1].ID] != "lost" {
		t.Fatalf("imported list stages = %v, want L1 interested and L2 lost", stages)
	}

	// the note and the one reminder follow the chunk event; the lost lead takes no reminder
	hosttest.WaitFor(t, "the lead's note", func() bool {
		n := r.F.Do(t, http.MethodGet, "/api/v1/crm/leads/"+res[0].ID+"/notes", r.Owner.AccessToken, nil)
		items := hosttest.DecodeInto[struct {
			Items []struct {
				Body string `json:"body"`
			} `json:"items"`
		}](t, n.Body).Items
		return n.Status == http.StatusOK && len(items) == 1 && items[0].Body == "met at the Jaipur fair"
	})
	hosttest.WaitFor(t, "the lead's reminder", func() bool {
		rem := r.F.Do(t, http.MethodGet, "/api/v1/crm/reminders?page_size=100", r.Owner.AccessToken, nil)
		if rem.Status != http.StatusOK {
			return false
		}
		items := hosttest.DecodeInto[struct {
			Items []struct {
				LeadID string `json:"lead_id"`
			} `json:"items"`
		}](t, rem.Body).Items
		for _, it := range items {
			if it.LeadID == res[1].ID {
				t.Fatalf("a lost lead got a reminder")
			}
		}
		return slices.ContainsFunc(items, func(it struct {
			LeadID string `json:"lead_id"`
		}) bool {
			return it.LeadID == res[0].ID
		})
	})

	// the clashing row and the bad stage reach the inbox
	hosttest.OpenInboxRow(t, r.F, r.Owner.AccessToken, "leads", "L3")
	hosttest.OpenInboxRow(t, r.F, r.Owner.AccessToken, "leads", "L4")

	// the same command id replays the stored answer
	cmd, again := uuid.NewString(), uuid.New()
	send := func() hosttest.HttpResp {
		return r.F.DoWithHeaders(t, http.MethodPost, hosttest.LeadsBulkURL, r.Owner.AccessToken,
			bulkimport.LandingRequest[crmcommand.ImportLeadRow]{ImportID: again, FileName: "leads.xlsx", LastChunk: true, Rows: rows[:1]},
			map[string]string{"X-Command-Id": cmd, "X-Forwarded-For": "198.51.100.52"})
	}
	first, second := send(), send()
	r.F.WantStatus(t, "first rerun", first, http.StatusOK)
	if second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
		t.Fatalf("the same X-Command-Id replays: header %q, bodies equal %v", second.Header.Get("X-Idempotent-Replay"), string(first.Body) == string(second.Body))
	}
	if got := hosttest.DecodeInto[hosttest.LandedAnswer](t, first.Body).Results[0]; got.State != "already_there" || got.ID != res[0].ID {
		t.Fatalf("rerun of L1 = %+v, want already_there under %s", got, res[0].ID)
	}
}
