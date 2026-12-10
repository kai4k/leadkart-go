// Command leadkart-import lands a v1 import workbook (docs/import/workbook-v1.md) in one company,
// sheet by sheet, through the API's bulk routes: every sheet's dry run first, then the commits.
//
//	leadkart-import --company <slug> --workbook <file> [--dry-run] [--reason "<text>"]
//
// LEADKART_API_URL names the Go API. The credentials come from the environment only, never from a
// flag: LEADKART_OPERATOR_EMAIL and LEADKART_OPERATOR_PASSWORD (a LeadKart operator, importing
// through an impersonation session that needs --reason), else LEADKART_ADMIN_EMAIL and
// LEADKART_ADMIN_PASSWORD (the company's admin). It prints each sheet's counts and writes
// <workbook>.result.xlsx beside the workbook.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/run"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
)

const usage = `usage: leadkart-import --company <slug> --workbook <file.xlsx> [--dry-run] [--reason "<text>"]`

// envAPIURL names the Go API.
const envAPIURL = "LEADKART_API_URL"

// requestTimeout bounds one request: a full chunk's commit takes seconds.
const requestTimeout = 2 * time.Minute

// credentialFlags are flags a credential could be passed by: each is a usage error, so a password
// never lands in a shell history or a process list.
var credentialFlags = []string{"password", "email", "token", "user", "username", "secret", "operator-password", "operator-email", "admin-password", "admin-email"}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := cli(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// cli runs the importer and answers its exit code: 0 done, 1 failed, 2 a usage error.
func cli(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	usageErr := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "leadkart-import: %v\n%s\n", err, usage)
		return 2
	}
	opts, err := parseArgs(args)
	if err != nil {
		return usageErr(err)
	}
	auth, err := client.AuthFromEnv(getenv, opts.reason)
	if err != nil {
		return usageErr(err)
	}
	apiURL := strings.TrimSpace(getenv(envAPIURL))
	if apiURL == "" {
		return usageErr(fmt.Errorf("set %s to the Go API's address", envAPIURL))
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
	c := client.New(apiURL, auth, opts.company, &http.Client{Timeout: requestTimeout}, time.Sleep)
	result := resultPath(opts.workbook)
	_, err = run.Import(ctx, c, book, run.Options{DryRun: opts.dryRun, FileName: filepath.Base(opts.workbook), Out: stdout, ResultPath: result})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "leadkart-import: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "Result: %s\n", result)
	return 0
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
		return options{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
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

// resultPath is <workbook>.result.xlsx beside the workbook.
func resultPath(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ".result.xlsx"
}
