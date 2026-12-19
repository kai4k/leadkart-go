package bridges

import (
	"context"

	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FileInfo tells Company Settings what a stored file is (ADR 0085), through the documents query.
type FileInfo struct {
	Files documentsquery.FileInfoHandler
}

var _ companysettingscommand.FileInfoReader = FileInfo{}

// FileInfo satisfies [companysettingscommand.FileInfoReader].
func (b FileInfo) FileInfo(ctx context.Context, tenantID tenant.ID, id string) (string, bool, error) {
	info, err := b.Files.Handle(ctx, documentsquery.FileInfoQuery{TenantID: tenantID, ID: file.ID(id)})
	if err != nil {
		return "", false, err
	}
	return info.Purpose, info.Found, nil
}
