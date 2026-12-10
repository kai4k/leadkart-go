package main

import (
	"bytes"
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
	require.Equal(t, "D:/wb/synthetic-v1.result.xlsx", resultPath("D:/wb/synthetic-v1.xlsx"))
	require.Equal(t, "book.result.xlsx", resultPath("book.XLSX"))
}
