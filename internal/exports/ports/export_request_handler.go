package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/exports/app/command"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

// Requests is the tablehttp.Requester of every exporting module: it records the ask, with the
// requester's claims, for the exports job (ADR 0094).
type Requests struct {
	Handler command.RequestExportHandler
}

var _ tablehttp.Requester = Requests{}

// Request records an ask and answers its id.
func (a Requests) Request(ctx context.Context, route, name string, format tablehttp.Format, q url.Values) (string, error) {
	tenantID, memberID, ok := authn.ExportCaller(ctx)
	claims, found := authn.ClaimsFromContext(ctx)
	if !ok || !found {
		return "", errors.New("export request: no caller on the context")
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("export request: %w", err)
	}
	id, err := a.Handler.Handle(ctx, command.RequestExportCommand{
		TenantID: tenantID, MembershipID: memberID, Claims: raw,
		Spec: exportrequest.Spec{Route: route, Name: name, Format: string(format), Query: q.Encode()},
	})
	if errors.Is(err, exportrequest.ErrPendingLimit) {
		return "", tablehttp.ErrPendingLimit
	}
	if err != nil {
		return "", fmt.Errorf("export request: %w", err)
	}
	return id.String(), nil
}
