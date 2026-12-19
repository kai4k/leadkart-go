package file

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // decoder of an accepted upload
	"image/png"
)

// Refusals of an uploaded image.
var (
	ErrUnsupportedType = errors.New("file: not a PNG or JPEG picture")
	ErrTooManyPixels   = errors.New("file: a side is over the pixel limit")
	ErrTooLarge        = errors.New("file: over the size limit")
)

// Normalise turns an uploaded PNG or JPEG into the PNG that is kept: only the pixels survive, so
// whatever else the upload carried is dropped. The header is read before any pixel is decoded.
func Normalise(raw []byte) (out []byte, width, height int, err error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: %w", ErrUnsupportedType, err)
	}
	// another package may register a further decoder: only these two are accepted
	if format != "png" && format != "jpeg" {
		return nil, 0, 0, ErrUnsupportedType
	}
	if cfg.Width > MaxSide || cfg.Height > MaxSide {
		return nil, 0, 0, ErrTooManyPixels
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: %w", ErrUnsupportedType, err)
	}
	var kept bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&kept, img); err != nil {
		return nil, 0, 0, fmt.Errorf("file: encode png: %w", err)
	}
	if int64(kept.Len()) > MaxBytes {
		return nil, 0, 0, ErrTooLarge
	}
	return kept.Bytes(), img.Bounds().Dx(), img.Bounds().Dy(), nil
}
