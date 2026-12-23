package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// FileInfo tells Company Settings what a stored file is (ADR 0085), through the documents query.
type FileInfo struct {
	Files documentsquery.FileInfoHandler
}

var _ companysettingscommand.FileInfoReader = FileInfo{}

// FileInfo satisfies [companysettingscommand.FileInfoReader].
func (b FileInfo) FileInfo(ctx context.Context, tenantID tenancy.ID, id string) (string, bool, error) {
	info, err := b.Files.Handle(ctx, documentsquery.FileInfoQuery{TenantID: tenantID, ID: file.ID(id)})
	if err != nil {
		return "", false, err
	}
	return info.Purpose, info.Found, nil
}
