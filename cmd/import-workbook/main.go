// Command leadkart-import lands a v1 import workbook (docs/import/workbook-v1.md) in one company,
// sheet by sheet, through the API's bulk routes: every sheet's dry run first, then the commits.
// helpText (printed by -h, and copied word for word in README.md) says how to run it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/run"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
)

const usage = `usage: leadkart-import --company <slug> --workbook <file.xlsx> [--dry-run] [--reason "<text>"]`

// helpText is the -h answer; README.md carries it word for word (TestREADME_CarriesTheHelpText).
const helpText = usage + `

Lands a v1 import workbook (docs/import/workbook-v1.md) in one company, sheet by sheet: every
sheet's dry run first, then the commits. It prints each sheet's counts and writes
<workbook>.result.xlsx beside the workbook (<workbook>.dry-run.result.xlsx for a dry run), one
row per source row with what it became.

Modes (credentials come from the environment only; a credential flag is a usage error):
  Operator mode  LEADKART_OPERATOR_EMAIL and LEADKART_OPERATOR_PASSWORD: a LeadKart operator
                 imports through a 60-minute impersonation session; --reason is required.
                 If the admin variables are set too, the operator credentials are used.
  Admin mode     LEADKART_ADMIN_EMAIL and LEADKART_ADMIN_PASSWORD: the company's admin signs
                 in to the company; --reason is ignored.

Signing in ends this account's other session (one device per login).

Environment:
  LEADKART_API_URL            the Go API's address, e.g. https://api.example.com; https only,
                              plain http only to localhost, 127.0.0.1 or ::1
  LEADKART_OPERATOR_EMAIL     operator mode: the operator's email
  LEADKART_OPERATOR_PASSWORD  operator mode: the operator's password
  LEADKART_ADMIN_EMAIL        admin mode: the company admin's email
  LEADKART_ADMIN_PASSWORD     admin mode: the company admin's password

Flags:
  --company <slug>     the company's slug (required)
  --workbook <file>    the v1 workbook, .xlsx (required)
  --dry-run            dry runs only: nothing is written
  --reason "<text>"    operator mode: the impersonation session's audit reason (at least 10 characters)
  -h, --help           this help

Exit codes: 0 done, 1 failed or cancelled (Ctrl+C), 2 a usage error.
`

// envAPIURL names the Go API.
const envAPIURL = "LEADKART_API_URL"

// requestTimeout bounds one request: a full chunk's commit takes seconds.
const requestTimeout = 2 * time.Minute

// credentialFlags are flags a credential could be passed by: each is a usage error, so a password
// never lands in a shell history or a process list.
var credentialFlags = []string{"password", "email", "token", "user", "username", "secret", "operator-password", "operator-email", "admin-password", "admin-email"}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// cli runs the importer and answers its exit code: 0 done, 1 failed or cancelled, 2 a usage error.
func cli(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	usageErr := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "leadkart-import: %v\n%s\n", err, usage)
		return 2
	}
	opts, err := parseArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = io.WriteString(stdout, helpText)
		return 0
	}
	if err != nil {
		return usageErr(err)
	}
	auth, err := client.AuthFromEnv(getenv, opts.reason)
	if err != nil {
		return usageErr(err)
	}
	warnCredentials(stderr, getenv, auth, opts.reason)
	apiURL := strings.TrimSpace(getenv(envAPIURL))
	if apiURL == "" {
		return usageErr(fmt.Errorf("set %s to the Go API's address", envAPIURL))
	}
	if err := checkAPIURL(apiURL); err != nil {
		return usageErr(err)
	}
	book, err := workbook.Read(opts.workbook)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "leadkart-import: %v\n", err)
		return 1
	}
	for _, w := range book.Warnings {
		_, _ = fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	if n := cellWarnings(book); n > 0 {
		_, _ = fmt.Fprintf(stderr, "warning: %d cells read with a warning; the result workbook names each\n", n)
	}
	c := client.New(apiURL, auth, opts.company, &http.Client{Timeout: requestTimeout}, client.Sleep)
	result := resultPath(opts.workbook, opts.dryRun)
	_, err = run.Import(ctx, c, book, run.Options{DryRun: opts.dryRun, FileName: filepath.Base(opts.workbook), Out: stdout, ResultPath: result, GSTRates: c})
	if _, serr := os.Stat(result); serr == nil {
		_, _ = fmt.Fprintf(stdout, "Result: %s\n", result)
	}
	switch {
	case ctx.Err() != nil:
		_, _ = fmt.Fprintf(stderr, "leadkart-import: cancelled: %v\n", err)
		return 1
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "leadkart-import: %v\n", err)
		return 1
	}
	return 0
}

// warnCredentials says which credentials win when both sets are present, and that --reason is
// ignored in admin mode. It never prints a credential's value.
func warnCredentials(stderr io.Writer, getenv func(string) string, auth client.Auth, reason string) {
	if auth.Mode == client.ModeOperator && getenv(client.EnvAdminEmail) != "" {
		_, _ = fmt.Fprintf(stderr, "warning: both %s and %s are set: the operator credentials are used\n", client.EnvOperatorEmail, client.EnvAdminEmail)
	}
	if auth.Mode == client.ModeAdmin && strings.TrimSpace(reason) != "" {
		_, _ = fmt.Fprintln(stderr, "warning: --reason is used only by an operator import: ignored")
	}
}

type options struct {
	company, workbook, reason string
	dryRun                    bool
}

func parseArgs(args []string) (options, error) {
	for _, a := range args {
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if strings.HasPrefix(a, "-") && isCredentialFlag(name) {
			return options{}, fmt.Errorf("--%s: credentials come from the environment only (%s and %s, or %s and %s)",
				name, client.EnvOperatorEmail, client.EnvOperatorPassword, client.EnvAdminEmail, client.EnvAdminPassword)
		}
	}
	var o options
	fs := flag.NewFlagSet("leadkart-import", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.company, "company", "", "the company's slug")
	fs.StringVar(&o.workbook, "workbook", "", "the v1 workbook (.xlsx)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "dry run only: nothing is written")
	fs.StringVar(&o.reason, "reason", "", "the impersonation session's audit reason (operator mode)")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	o.company, o.workbook = strings.TrimSpace(o.company), strings.TrimSpace(o.workbook)
	switch {
	case fs.NArg() > 0:
		// Its position, never its value: a stray argument may be a pasted secret.
		return options{}, errors.New("unexpected argument " + strconv.Itoa(len(args)-fs.NArg()+1))
	case o.company == "":
		return options{}, errors.New("--company is required")
	case o.workbook == "":
		return options{}, errors.New("--workbook is required")
	}
	return o, nil
}

func isCredentialFlag(name string) bool {
	for _, f := range credentialFlags {
		if strings.EqualFold(name, f) {
			return true
		}
	}
	return false
}

// cellWarnings counts the warnings on the book's rows.
func cellWarnings(b *workbook.Book) int {
	n := 0
	for _, s := range b.Sheets {
		for _, r := range s.Rows {
			n += len(r.Warnings)
		}
	}
	return n
}

// resultPath is <workbook>.result.xlsx beside the workbook, <workbook>.dry-run.result.xlsx for a
// dry run.
func resultPath(path string, dryRun bool) string {
	suffix := ".result.xlsx"
	if dryRun {
		suffix = ".dry-run.result.xlsx"
	}
	return strings.TrimSuffix(path, filepath.Ext(path)) + suffix
}

// checkAPIURL refuses an API address the credentials could leave in clear text: https only, except
// plain http to this machine (localhost, 127.0.0.1, ::1) for a local API (final review I3).
func checkAPIURL(raw string) error {
	u, err := url.Parse(raw)
	if err == nil && u.Host != "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			return nil
		case "http":
			if h := u.Hostname(); h == "localhost" || h == "127.0.0.1" || h == "::1" {
				return nil
			}
		}
	}
	return fmt.Errorf("%s must be an https:// address (plain http only to localhost, 127.0.0.1 or ::1)", envAPIURL)
}
