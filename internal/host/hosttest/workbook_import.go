//go:build integration

package hosttest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	importrun "github.com/leadkart/leadkart-go/cmd/import-workbook/run"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/host"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// newWorkbookWorld is a fresh company (name, slug and admin only) on the API as cmd/api serves it to an
// import: every per-row kind with its own keys and retry, the Import inbox, Home's data
// completeness and the receivables.
func NewWorkbookWorld(t *testing.T) (HTTPFixture, RegisteredTenant) {
	t.Helper()
	fx, _ := NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		apps := host.WireImporting(DepsOf(pool, time.Now))
		return host.WireCrm(DepsOf(pool, time.Now)), apps.Orders, []host.ServerOption{
			host.WithPurchase(apps.Purchase), host.WithImports(apps.Imports), host.WithHome(host.WireHome(DepsOf(pool, time.Now))),
		}
	})
	return fx, fx.RegisterAndLogin(t, "wbhttp")
}

// operatorSignIn answers the CLI's password sign-in with a platform operator's token minted for the
// test (operators are seeded operationally, never signed in by password in a fixture) and sends every
// other request to the API: the company lookup, the impersonation session and every chunk are real.
type operatorSignIn struct {
	token string
	next  http.RoundTripper
}

func (o operatorSignIn) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost || r.URL.Path != "/api/v1/auth/login" {
		return o.next.RoundTrip(r)
	}
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	body, err := json.Marshal(map[string]string{"access_token": o.token})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)), Request: r,
	}, nil
}

// landedRows are a run's committed answers by kind and source key: a key the workbook repeats has one
// answer per row, in row order.
type LandedRows map[string]map[string][]bulkimport.Landed

// recordingLander keeps every row's answer of one pass: the commits, or (dryRun) the dry runs. A dry-run
// chunk sent again (its first row the previous chunk's of the kind: the importer sends back what an earlier
// chunk took, or cuts the chunk) replaces that chunk's answers.
type recordingLander struct {
	next   importrun.Lander
	dryRun bool
	landed LandedRows
	last   map[string][]bulkimport.Landed // each kind's latest chunk answers
}

func (l *recordingLander) Land(ctx context.Context, kind string, req client.Request) (client.Answer, error) {
	ans, err := l.next.Land(ctx, kind, req)
	if err != nil || req.DryRun != l.dryRun {
		return ans, err
	}
	if l.landed[kind] == nil {
		l.landed[kind] = map[string][]bulkimport.Landed{}
	}
	if prev := l.last[kind]; len(prev) > 0 && len(ans.Results) > 0 && prev[0].SourceKey == ans.Results[0].SourceKey {
		for _, r := range prev { // the chunk sent again: its later answer is its
			l.landed[kind][r.SourceKey] = l.landed[kind][r.SourceKey][:len(l.landed[kind][r.SourceKey])-1]
		}
	}
	if l.last == nil {
		l.last = map[string][]bulkimport.Landed{}
	}
	l.last[kind] = ans.Results
	for _, r := range ans.Results {
		l.landed[kind][r.SourceKey] = append(l.landed[kind][r.SourceKey], r)
	}
	return ans, nil
}

// importer is the CLI's run of one workbook into the company, as a LeadKart operator.
type importer struct {
	Book *workbook.Book
	file string
	cl   *client.Client
}

func NewImporter(t *testing.T, f HTTPFixture, company RegisteredTenant, path string) importer {
	t.Helper()
	book, err := workbook.Read(path)
	if err != nil {
		t.Fatalf("read the workbook: %v", err)
	}
	p := permission.IdentityPermissions
	operator := MintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	hc := &http.Client{Transport: operatorSignIn{token: operator, next: http.DefaultTransport}}
	auth := client.Auth{Mode: client.ModeOperator, Email: "operator@platform.test", Password: "not-sent", Reason: "Onboarding test import"}
	return importer{Book: book, file: filepath.Base(path), cl: client.New(f.URL, auth, company.Slug, hc, client.Sleep)}
}

// run lands the workbook (a dry run, or the dry runs and the commits) and answers each (sheet, kind)'s line
// ([lineOf]) and every row's answer of the last pass (the dry runs of a dry run, else the commits).
func (im importer) Run(t *testing.T, dryRun bool) (map[string]SheetCounts, LandedRows) {
	t.Helper()
	rec := &recordingLander{next: im.cl, dryRun: dryRun, landed: LandedRows{}}
	var out strings.Builder
	sums, err := importrun.Import(t.Context(), rec, im.Book, importrun.Options{DryRun: dryRun, FileName: im.file, Out: &out})
	if err != nil {
		t.Fatalf("import (dry run %v): %v\n%s", dryRun, err, out.String())
	}
	counts := map[string]SheetCounts{}
	for _, s := range sums {
		if s.Refused != "" {
			t.Fatalf("%s refused: %s", s.Sheet, s.Refused)
		}
		counts[LineOf(s.Sheet, s.Kind)] = SheetCounts{Created: s.Created, Incomplete: s.Incomplete, AlreadyThere: s.AlreadyThere, ToFix: s.ToFix}
	}
	return counts, rec.landed
}

// sheet is the read sheet called name.
func (im importer) Sheet(t *testing.T, name string) workbook.SheetData {
	t.Helper()
	for _, s := range im.Book.Sheets {
		if s.Sheet.Name == name {
			return s
		}
	}
	t.Fatalf("the workbook has no sheet %q", name)
	return workbook.SheetData{}
}

// lineOf names one (sheet, kind)'s line: a sheet that lands as two kinds has two.
func LineOf(sheet, kind string) string { return sheet + "/" + kind }

// sheetCounts is one (sheet, kind)'s line: created, incomplete, already there, to fix.
type SheetCounts struct{ Created, Incomplete, AlreadyThere, ToFix int }

func (c SheetCounts) Rows() int { return c.Created + c.Incomplete + c.AlreadyThere + c.ToFix }

// answered is a sheet row with the answer its kind gave it.
type answered struct {
	Row workbook.Row
	L   bulkimport.Landed
}

// takes reports whether the kind lands the row (a kind with no filter takes every row).
func Takes(k workbook.KindRoute, r workbook.Row) bool { return k.Filter == nil || k.Filter(r.Members) }

// answersOf pairs each row of s the kind takes with its answer, in row order (a repeated key's rows take
// its answers in turn).
func (l LandedRows) AnswersOf(t *testing.T, s workbook.SheetData, k workbook.KindRoute) []answered {
	t.Helper()
	var out []answered
	seen := map[string]int{}
	for _, r := range s.Rows {
		if !Takes(k, r) {
			continue
		}
		key := r.Members["source_key"]
		got := l[k.Kind][key]
		if seen[key] >= len(got) {
			t.Fatalf("no answer for %s row %d (%s as %s)", s.Sheet.Name, r.Number, key, k.Kind)
		}
		out = append(out, answered{r, got[seen[key]]})
		seen[key]++
	}
	return out
}

// kindOf is the kind of a sheet's route.
func KindOf(t *testing.T, s workbook.SheetData, kind string) workbook.KindRoute {
	t.Helper()
	for _, k := range s.Sheet.Kinds {
		if k.Kind == kind {
			return k
		}
	}
	t.Fatalf("sheet %s lands no %s", s.Sheet.Name, kind)
	return workbook.KindRoute{}
}

// wantForetold checks that the dry run answered each row of a (sheet, kind) as the commit did: the same state
// and reasons, each naming the same field and row (the commit names the records it made too, which a dry
// run never makes).
func WantForetold(t *testing.T, line string, dry, commit []answered) {
	t.Helper()
	if len(dry) != len(commit) {
		t.Errorf("%s: the dry run answered %d rows, the commit %d", line, len(dry), len(commit))
		return
	}
	for i, a := range commit {
		d := dry[i]
		if d.L.State != a.L.State || !slices.Equal(reasonsNamed(d.L.Reasons), reasonsNamed(a.L.Reasons)) {
			t.Errorf("%s row %d: the dry run answered %s %v, the commit %s %v", line, a.Row.Number, d.L.State, reasonsNamed(d.L.Reasons), a.L.State, reasonsNamed(a.L.Reasons))
		}
		if !slices.EqualFunc(d.L.Notes, a.L.Notes, SameNote) {
			t.Errorf("%s row %d: the dry run noted %+v, the commit %+v", line, a.Row.Number, d.L.Notes, a.L.Notes)
		}
	}
}

// sameNote is two notes that say the same: field, code, original, and the row or record each names.
func SameNote(a, b completeness.Note) bool {
	refA, refB := a.Ref, b.Ref
	a.Ref, b.Ref = nil, nil
	return a == b && (refA == nil) == (refB == nil) && (refA == nil || *refA == *refB)
}

// reasonsNamed is each reason's code, field and the row it names, without the record.
func reasonsNamed(rs []bulkimport.Reason) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		s := r.Code + " " + r.Field
		if r.Ref != nil {
			s += " " + string(r.Ref.Kind) + ":" + r.Ref.SourceKey
		}
		out = append(out, s)
	}
	return out
}
