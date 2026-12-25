package file

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // decoder of an accepted upload
	"image/png"
	"slices"
)

// Refusals of an uploaded file.
var (
	ErrUnsupportedType = errors.New("file: not an accepted type")
	ErrTooManyPixels   = errors.New("file: a side is over the pixel limit")
	ErrTooLarge        = errors.New("file: over the size limit")
)

// Kept is what is stored of an upload. A PDF has no width and height.
type Kept struct {
	Bytes         []byte
	ContentType   string
	Width, Height int
}

func (r PurposeRule) accepts(k Kind) bool { return slices.Contains(r.Kinds, k) }

// pdfTail is how far from the end a PDF's end marker may be.
const pdfTail = 1024

// Normalise turns an upload into what is kept under rule. A PDF is kept as sent. A PNG or JPEG is
// re-encoded as PNG: only the pixels survive, so whatever else it carried is dropped, and its header
// is read before any pixel is decoded.
func Normalise(raw []byte, rule PurposeRule) (Kept, error) {
	if rule.accepts(KindPDF) && bytes.HasPrefix(raw, []byte("%PDF-")) {
		switch {
		case !bytes.Contains(raw[max(0, len(raw)-pdfTail):], []byte("%%EOF")):
			return Kept{}, ErrUnsupportedType
		case int64(len(raw)) > rule.MaxBytes:
			return Kept{}, ErrTooLarge
		}
		return Kept{Bytes: raw, ContentType: ContentTypePDF}, nil
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return Kept{}, fmt.Errorf("%w: %w", ErrUnsupportedType, err)
	}
	// another package may register a further decoder: only these two are accepted
	if format != "png" && format != "jpeg" {
		return Kept{}, ErrUnsupportedType
	}
	if cfg.Width > rule.MaxSide || cfg.Height > rule.MaxSide {
		return Kept{}, ErrTooManyPixels
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return Kept{}, fmt.Errorf("%w: %w", ErrUnsupportedType, err)
	}
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&out, img); err != nil {
		return Kept{}, fmt.Errorf("file: encode png: %w", err)
	}
	if int64(out.Len()) > rule.MaxBytes {
		return Kept{}, ErrTooLarge
	}
	return Kept{Bytes: out.Bytes(), ContentType: ContentTypePNG, Width: img.Bounds().Dx(), Height: img.Bounds().Dy()}, nil
}
