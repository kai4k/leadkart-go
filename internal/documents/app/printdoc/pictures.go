package printdoc

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// Picturer is a document's data: it embeds Sheet, whose Meta and Letterhead the copy heading reads
// and whose pictures it refers to by file name.
type Picturer interface {
	// Pictures maps a file name a template uses to the src that replaces it.
	Pictures() map[string]string
}

// fileScheme precedes the id of an uploaded picture in an archived page.
const fileScheme = "file:"

// ContentGetter reads an uploaded picture's bytes.
type ContentGetter interface {
	GetContent(ctx context.Context, tenantID tenancy.ID, id file.ID) ([]byte, error)
}

var fileSrc = regexp.MustCompile(`src="file:([0-9a-fA-F-]{36})"`)

// DataURI is png inline.
func DataURI(png []byte) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}

// Inline puts the company's uploaded pictures into an archived page, which keeps only their ids.
func Inline(ctx context.Context, files ContentGetter, tenantID tenancy.ID, page []byte) ([]byte, error) {
	uris := map[string][]byte{}
	var failed error
	out := fileSrc.ReplaceAllFunc(page, func(m []byte) []byte {
		id := string(fileSrc.FindSubmatch(m)[1])
		uri, ok := uris[id]
		if !ok {
			png, err := files.GetContent(ctx, tenantID, file.ID(id))
			if err != nil {
				failed = fmt.Errorf("picture %s: %w", id, err)
				return m
			}
			uri = []byte(`src="` + DataURI(png) + `"`)
			uris[id] = uri
		}
		return uri
	})
	return out, failed
}
