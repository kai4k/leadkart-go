package ports

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// contactFaults is every error a console handler can return and the answer it maps to. TestContactFaults_EveryConsoleErrorHasARow
// reads the packages' source and fails when an error is declared that has no row, so none can answer 500 by omission.
var contactFaults = map[string]struct {
	err    error
	status int
	code   string
}{
	"command.ErrContactNotFound":        {command.ErrContactNotFound, http.StatusNotFound, ErrCodeContactNotFound},
	"command.ErrWriteConflict":          {command.ErrWriteConflict, http.StatusConflict, ErrCodeWriteConflict},
	"command.ErrContactAlreadyTerminal": {command.ErrContactAlreadyTerminal, http.StatusConflict, ErrCodeContactAlreadyTerminal},
	"query.ErrContactNotFound":          {query.ErrContactNotFound, http.StatusNotFound, ErrCodeContactNotFound},
	"unverifiedcontact.ErrNotFound":     {unverifiedcontact.ErrNotFound, http.StatusNotFound, ErrCodeContactNotFound},
	"unverifiedcontact.ErrInvalid":      {fmt.Errorf("%w: x", unverifiedcontact.ErrInvalid), http.StatusUnprocessableEntity, "route_invalid"},
	"unverifiedcontact.ErrDoNotContact": {unverifiedcontact.ErrDoNotContact, http.StatusConflict, ErrCodeDoNotContact},
	"unverifiedcontact.ErrNotEditable":  {unverifiedcontact.ErrNotEditable, http.StatusConflict, ErrCodeContactNotEditable},
	"unverifiedcontact.ErrDuplicate":    {&unverifiedcontact.DuplicateError{Holder: unverifiedcontact.Holder{Kind: unverifiedcontact.HolderLead, ID: "x"}}, http.StatusConflict, ErrCodeContactDuplicate},
	"verificationcall.ErrInvalid":       {fmt.Errorf("%w: x", verificationcall.ErrInvalid), http.StatusUnprocessableEntity, "route_invalid"},
	"leadform.ErrInvalid":               {fmt.Errorf("%w: x", leadform.ErrInvalid), http.StatusUnprocessableEntity, ErrCodeInvalidLeadForm},
	"platformlead.ErrInvalid":           {fmt.Errorf("%w: x", platformlead.ErrInvalid), http.StatusUnprocessableEntity, ErrCodeInvalidLeadForm},
}

func TestContactFaults_EachErrorAnswersItsStatusAndCode(t *testing.T) {
	t.Parallel()
	for name, row := range contactFaults {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			if !writeContactFault(rec, fmt.Errorf("wrapped: %w", row.err), "route_invalid") {
				t.Fatalf("%s is not mapped: it would answer 500", name)
			}
			if rec.Code != row.status || !strings.Contains(rec.Body.String(), `"error":"`+row.code+`"`) {
				t.Errorf("%s answers %d %s, want %d %s", name, rec.Code, rec.Body.String(), row.status, row.code)
			}
		})
	}
	if writeContactFault(httptest.NewRecorder(), errors.New("boom"), "route_invalid") {
		t.Error("an unknown error was mapped: it must answer 500")
	}
}

// The source a console handler's errors are declared in: a package directory or one file.
var consoleErrorSources = []string{
	"../domain/unverifiedcontact", "../domain/verificationcall", "../domain/leadform", "../domain/platformlead/platformlead.go",
	"../app/command/log_verification_call.go", "../app/command/verify_unverified_contact.go", "../app/command/edit_unverified_contact.go", "../app/query/contact_detail.go",
}

// declaredErrors lists the `Err... = errors.New(...)` variables of the files (test files aside) as "package.Name".
func declaredErrors(t *testing.T, path string) []string {
	t.Helper()
	var files []string
	if strings.HasSuffix(path, ".go") {
		files = []string{path}
	} else {
		entries, err := os.ReadDir(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, e := range entries {
			if n := e.Name(); strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
				files = append(files, path+"/"+n)
			}
		}
	}
	var out []string
	for _, f := range files {
		file, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, name := range spec.Names {
				if !strings.HasPrefix(name.Name, "Err") || i >= len(spec.Values) {
					continue
				}
				call, isCall := spec.Values[i].(*ast.CallExpr)
				if !isCall {
					continue
				}
				if sel, isSel := call.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "New" {
					out = append(out, file.Name.Name+"."+name.Name)
				}
			}
			return true
		})
	}
	return out
}

func TestContactFaults_EveryConsoleErrorHasARow(t *testing.T) {
	t.Parallel()
	found := 0
	for _, src := range consoleErrorSources {
		for _, name := range declaredErrors(t, src) {
			found++
			if _, ok := contactFaults[name]; !ok {
				t.Errorf("%s can reach a console handler and has no row in contactFaults and no mapping in writeContactFault: it would answer 500", name)
			}
		}
	}
	if found != len(contactFaults) {
		t.Errorf("found %d declared errors for %d rows: a row stands for an error that is gone, or the scan lost a file", found, len(contactFaults))
	}
}

// failingUpdate answers every update with err, as a transaction the database rolled back does.
type failingUpdate struct {
	unverifiedcontact.Repository
	err error
}

func (f failingUpdate) UpdateByID(context.Context, unverifiedcontact.ID, func(*unverifiedcontact.UnverifiedContact) (bool, error)) error {
	return f.err
}

// A deadlock the database broke (40P01) in an edit is a retryable write conflict, not an unnamed failure; any other database
// error stays one.
func TestEdit_ADeadlockIsAWriteConflict(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	edit := func(cause error) error {
		return command.NewEditUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(contacts), failingUpdate{contacts, cause}, platformtest.NewFakeMobileRegistry(contacts), func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }).
			Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: unverifiedcontact.ID(ids.NewV7().String()), Form: leadform.Form{}, EditedBy: unverifiedcontact.MembershipID(ids.NewV7().String())})
	}
	deadlock := fmt.Errorf("update: %w", &pgconn.PgError{Code: pg.SQLStateDeadlockDetected})
	if err := edit(deadlock); !errors.Is(err, command.ErrWriteConflict) || !errors.Is(err, deadlock) {
		t.Errorf("a deadlock = %v, want ErrWriteConflict keeping its cause", err)
	}
	if err := edit(&pgconn.PgError{Code: "23505"}); errors.Is(err, command.ErrWriteConflict) {
		t.Errorf("a unique violation = %v, want it left as it is", err)
	}
}
