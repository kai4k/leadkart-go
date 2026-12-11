package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbooktest"
)

func env(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }

var operatorEnv = env(map[string]string{
	"LEADKART_API_URL": "http://127.0.0.1:1", "LEADKART_OPERATOR_EMAIL": "op@example.com", "LEADKART_OPERATOR_PASSWORD": "secret-password",
})

func cliRun(t *testing.T, args []string, getenv func(string) string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := cli(t.Context(), args, getenv, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCLI_RefusesCredentialFlags(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"--password", "-password=x", "--email", "--token", "--operator-password"} {
		code, _, stderr := cliRun(t, []string{"--company", "acme", "--workbook", "w.xlsx", flag, "x"}, operatorEnv)
		require.Equal(t, 2, code, flag)
		require.Contains(t, stderr, "LEADKART_OPERATOR_EMAIL", flag)
		require.NotContains(t, stderr, "secret-password")
	}
}

func TestCLI_UsageErrors(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"no company":  {"--workbook", "w.xlsx", "--reason", "Onboarding import"},
		"no workbook": {"--company", "acme", "--reason", "Onboarding import"},
		"extra args":  {"--company", "acme", "--workbook", "w.xlsx", "--reason", "Onboarding import", "more"},
		"no reason":   {"--company", "acme", "--workbook", "w.xlsx"},
	} {
		code, _, stderr := cliRun(t, args, operatorEnv)
		require.Equal(t, 2, code, name)
		require.Contains(t, stderr, "usage: leadkart-import", name)
	}
	code, _, stderr := cliRun(t, []string{"--company", "acme", "--workbook", "w.xlsx", "--reason", "Onboarding import"},
		env(map[string]string{"LEADKART_OPERATOR_EMAIL": "op@example.com", "LEADKART_OPERATOR_PASSWORD": "p"}))
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "LEADKART_API_URL")
}

// A workbook the importer cannot read stops it before it signs in.
func TestCLI_ReadsTheWorkbookBeforeSigningIn(t *testing.T) {
	t.Parallel()
	f := workbooktest.Build(1, workbooktest.Small)
	require.NoError(t, f.SetCellValue("Read me", "B1", 2))
	path := workbooktest.Write(t, f)
	code, _, stderr := cliRun(t, []string{"--company", "acme", "--workbook", path, "--reason", "Onboarding import"}, operatorEnv)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "workbook version 2: this importer reads version 1")
}

func TestResultPath(t *testing.T) {
	t.Parallel()
	require.Equal(t, "D:/wb/synthetic-v1.result.xlsx", resultPath("D:/wb/synthetic-v1.xlsx", false))
	require.Equal(t, "book.result.xlsx", resultPath("book.XLSX", false))
	require.Equal(t, "D:/wb/synthetic-v1.dry-run.result.xlsx", resultPath("D:/wb/synthetic-v1.xlsx", true))
}

func TestCLI_HelpListsTheModesTheVariablesAndTheSessionNote(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"-h", "--help"} {
		code, stdout, _ := cliRun(t, []string{flag}, env(nil))
		require.Equal(t, 0, code, flag)
		require.Equal(t, helpText, stdout)
	}
	for _, want := range []string{
		"LEADKART_API_URL", "LEADKART_OPERATOR_EMAIL", "LEADKART_OPERATOR_PASSWORD", "LEADKART_ADMIN_EMAIL",
		"LEADKART_ADMIN_PASSWORD", "--company", "--workbook", "--dry-run", "--reason", "Operator mode", "Admin mode",
		"Signing in ends this account's other session (one device per login).",
	} {
		require.Contains(t, helpText, want)
	}
}

// The README carries the help text word for word, and the generator's command.
func TestREADME_CarriesTheHelpText(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("README.md")
	require.NoError(t, err)
	readme := strings.ReplaceAll(string(raw), "\r\n", "\n")
	require.Contains(t, readme, helpText)
	require.Contains(t, readme, "go run ./cmd/import-workbook/workbooktest/gentest")
}

func TestCLI_NeverEchoesAStrayArgument(t *testing.T) {
	t.Parallel()
	code, _, stderr := cliRun(t, []string{"--company", "acme", "--workbook", "w.xlsx", "--reason", "Onboarding import", "hunter2-pasted"}, operatorEnv)
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "unexpected argument 7")
	require.NotContains(t, stderr, "hunter2-pasted")
}

func TestCLI_SaysWhichCredentialsWinAndWhatIsIgnored(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing.xlsx")
	_, _, stderr := cliRun(t, []string{"--company", "acme", "--workbook", missing, "--reason", "Onboarding import"}, env(map[string]string{
		"LEADKART_API_URL": "http://127.0.0.1:1", "LEADKART_OPERATOR_EMAIL": "op@example.com", "LEADKART_OPERATOR_PASSWORD": "p",
		"LEADKART_ADMIN_EMAIL": "admin@example.com", "LEADKART_ADMIN_PASSWORD": "q",
	}))
	require.Contains(t, stderr, "warning: both LEADKART_OPERATOR_EMAIL and LEADKART_ADMIN_EMAIL are set: the operator credentials are used")

	_, _, stderr = cliRun(t, []string{"--company", "acme", "--workbook", missing, "--reason", "Onboarding import"}, env(map[string]string{
		"LEADKART_API_URL": "http://127.0.0.1:1", "LEADKART_ADMIN_EMAIL": "admin@example.com", "LEADKART_ADMIN_PASSWORD": "q",
	}))
	require.Contains(t, stderr, "warning: --reason is used only by an operator import: ignored")
}

// SIGINT or SIGTERM cancels the run's context: it ends with exit 1, says so, and still leaves the
// result workbook of what it did.
func TestCLI_ACancelledRunEndsCleanlyWithItsResult(t *testing.T) {
	t.Parallel()
	path := workbooktest.Write(t, workbooktest.Build(1, workbooktest.Small))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out, errOut bytes.Buffer
	code := cli(ctx, []string{"--company", "acme", "--workbook", path, "--reason", "Onboarding import"}, operatorEnv, &out, &errOut)
	require.Equal(t, 1, code)
	require.Contains(t, errOut.String(), "leadkart-import: cancelled")
	result := resultPath(path, false)
	require.Contains(t, out.String(), "Result: "+result)
	require.FileExists(t, result)
}

// Final review I3: the credentials and the import travel only over https; plain http is for a local
// API only (localhost, 127.0.0.1, ::1). Anything else is a usage error, before the workbook is read.
func TestCLI_RefusesAnAPIAddressThatIsNotHTTPSUnlessLocal(t *testing.T) {
	t.Parallel()
	args := []string{"--company", "acme", "--workbook", "missing.xlsx", "--reason", "Onboarding import"}
	withURL := func(u string) func(string) string {
		return env(map[string]string{"LEADKART_API_URL": u, "LEADKART_OPERATOR_EMAIL": "op@example.com", "LEADKART_OPERATOR_PASSWORD": "secret-password"})
	}
	for _, u := range []string{"http://api.example.com", "http://10.0.0.5:8080", "ftp://api.example.com", "api.example.com", "http://localhost.example.com", "https://"} {
		code, _, stderr := cliRun(t, args, withURL(u))
		require.Equal(t, 2, code, u)
		require.Contains(t, stderr, "LEADKART_API_URL must be an https:// address", u)
		require.NotContains(t, stderr, "secret-password", u)
	}
	for _, u := range []string{"https://api.example.com", "http://localhost:8081", "http://127.0.0.1:1", "http://[::1]:8081", "HTTPS://API.EXAMPLE.COM/"} {
		code, _, stderr := cliRun(t, args, withURL(u))
		require.Equal(t, 1, code, u) // past the address: the missing workbook stops it
		require.NotContains(t, stderr, "must be an https", u)
	}
}
