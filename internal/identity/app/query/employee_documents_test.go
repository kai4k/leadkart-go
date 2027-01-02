package query_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument/employeedocumenttest"
)

type reachAll struct{}

func (reachAll) Reaches(context.Context, tenancy.ID, authority.Actor, memberid.ID, time.Time) (bool, error) {
	return true, nil
}

type noNames struct{ query.MemberNameReader }

type noContent struct{}

func (noContent) Content(context.Context, tenancy.ID, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func TestEmployeeDocuments_ListWalksPastOnePage(t *testing.T) {
	t.Parallel()
	repo := employeedocumenttest.NewFakeRepository()
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	const total = pagination.MaxPageSize + 5
	for range total {
		id := uuid.Must(uuid.NewV7()).String()
		d := employeedocument.UnmarshalFromDB(employeedocument.State{
			ID: employeedocument.ID(id), TenantID: "t1", Member: "m1", FileID: id, UploadedAt: at, ArchivedAt: at,
		})
		if err := repo.Add(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
	q := query.NewEmployeeDocumentQueries(repo, reachAll{}, noNames{}, noContent{}, func() time.Time { return at })
	seen := map[employeedocument.ID]bool{}
	var after pagination.Cursor
	for range 3 {
		page, _, err := q.List(t.Context(), "t1", authority.Actor{}, "m1", true, after)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range page.Items {
			seen[v.ID] = true
		}
		if !page.HasMore {
			break
		}
		if after, err = pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListIdentityEmployeeDocuments, tenancy.ID("t1"))); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != total {
		t.Fatalf("walked %d documents, want %d", len(seen), total)
	}
}
