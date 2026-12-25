package file_test

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

func picture(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	return img
}

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, picture(w, h)))
	return b.Bytes()
}

// pngHeader is a PNG signature and IHDR naming w×h, with no pixel data at all.
func pngHeader(w, h uint32) []byte {
	ihdr := []byte("IHDR")
	ihdr = binary.BigEndian.AppendUint32(ihdr, w)
	ihdr = binary.BigEndian.AppendUint32(ihdr, h)
	ihdr = append(ihdr, 8, 6, 0, 0, 0)
	out := []byte("\x89PNG\r\n\x1a\n")
	out = binary.BigEndian.AppendUint32(out, 13)
	out = append(out, ihdr...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(ihdr))
}

// kept is a PNG of w×h as Normalise would answer it.
func kept(body []byte, w, h int) file.Kept {
	return file.Kept{Bytes: body, ContentType: file.ContentTypePNG, Width: w, Height: h}
}

func letterhead(raw []byte) (file.Kept, error) {
	return file.Normalise(raw, file.Purposes[file.PurposeSignature])
}

func TestNormalise_PNGAndJPEGBecomePNG(t *testing.T) {
	t.Parallel()
	var j bytes.Buffer
	require.NoError(t, jpeg.Encode(&j, picture(30, 20), nil))
	for name, raw := range map[string][]byte{"png": pngOf(t, 30, 20), "jpeg": j.Bytes()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := letterhead(raw)
			require.NoError(t, err)
			require.Equal(t, 30, got.Width)
			require.Equal(t, 20, got.Height)
			_, format, err := image.Decode(bytes.NewReader(got.Bytes))
			require.NoError(t, err)
			require.Equal(t, "png", format)
		})
	}
}

func TestNormalise_DropsWhatFollowsThePicture(t *testing.T) {
	t.Parallel()
	got, err := letterhead(append(pngOf(t, 8, 8), []byte("PK\x03\x04smuggled")...))
	require.NoError(t, err)
	require.NotContains(t, string(got.Bytes), "smuggled")
}

func TestNormalise_RefusesOthers(t *testing.T) {
	t.Parallel()
	var g bytes.Buffer
	require.NoError(t, gif.Encode(&g, picture(4, 4), nil))
	for name, raw := range map[string][]byte{
		"empty":    nil,
		"gif":      g.Bytes(),
		"svg":      []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`),
		"pdf":      []byte("%PDF-1.7\n"),
		"polyglot": append([]byte("\x89PNG\r\n\x1a\n"), []byte("PK\x03\x04not a picture")...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := letterhead(raw)
			require.ErrorIs(t, err, file.ErrUnsupportedType)
		})
	}
}

func TestNormalise_RefusesHugeSidesWithoutDecoding(t *testing.T) {
	t.Parallel()
	// no pixel data: decoding would answer "unsupported", so too-many-pixels proves the header alone refused
	for _, side := range [][2]uint32{{5000, 10}, {10, 5000}, {4097, 4097}} {
		_, err := letterhead(pngHeader(side[0], side[1]))
		require.ErrorIs(t, err, file.ErrTooManyPixels, "%v", side)
	}
}

func TestNormalise_RefusesAPictureThatGrowsPastTheCap(t *testing.T) {
	t.Parallel()
	img := image.NewRGBA(image.Rect(0, 0, 900, 900))
	state := uint32(1)
	for i := range img.Pix {
		state = state*1664525 + 1013904223
		img.Pix[i] = byte(state >> 24)
	}
	var j bytes.Buffer
	require.NoError(t, jpeg.Encode(&j, img, &jpeg.Options{Quality: 60}))
	require.Less(t, int64(j.Len()), file.MaxBytes)
	_, err := letterhead(j.Bytes())
	require.ErrorIs(t, err, file.ErrTooLarge)
}

func TestFile_NewNeedsExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	tid := tenancy.ID(uuid.NewString())
	member, operator := memberid.ID(uuid.NewString()), uuid.NewString()
	body := pngOf(t, 4, 3)
	build := func(a file.Author) (*file.File, error) {
		return file.New(file.ID(uuid.NewString()), tid, file.PurposeSignature, kept(body, 4, 3), "sign.png", a, now)
	}
	_, err := build(file.Author{})
	require.ErrorIs(t, err, file.ErrInvalid)
	_, err = build(file.Author{MembershipID: member, OperatorPersonID: operator})
	require.ErrorIs(t, err, file.ErrInvalid)
	f, err := build(file.Author{OperatorPersonID: operator})
	require.NoError(t, err)
	require.Equal(t, "t/"+tid.String()+"/files/"+f.ID().String()+".png", f.ObjectKey())
	require.Equal(t, int64(len(body)), f.SizeBytes())
}

func TestFile_NewKeepsTheNameShortAndKnownPurposes(t *testing.T) {
	t.Parallel()
	author := file.Author{MembershipID: memberid.ID(uuid.NewString())}
	tid := tenancy.ID(uuid.NewString())
	long := "C:\\photos\\" + string(bytes.Repeat([]byte("é"), 300)) + ".png"
	f, err := file.New(file.ID(uuid.NewString()), tid, file.PurposeLetterheadLogo, kept(pngOf(t, 2, 2), 2, 2), long, author, time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, []rune(f.OriginalName()), 200)
	_, err = file.New(file.ID(uuid.NewString()), tid, "avatar", kept(pngOf(t, 2, 2), 2, 2), "a.png", author, time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	require.ErrorIs(t, err, file.ErrInvalid)
}

func TestNormalise_KeepsAWholePDFOfAnEmployeeAsSent(t *testing.T) {
	t.Parallel()
	rule := file.Purposes[file.PurposeEmployee]
	raw := []byte("%PDF-1.7\nbody\n%%EOF\n")
	got, err := file.Normalise(raw, rule)
	require.NoError(t, err)
	require.Equal(t, file.Kept{Bytes: raw, ContentType: file.ContentTypePDF}, got)

	for name, bad := range map[string][]byte{
		"cut short":         []byte("%PDF-1.7\nbody"),
		"marker not at end": append([]byte("%PDF-1.7\n%%EOF\n"), make([]byte, 2000)...),
		"not at the start":  []byte("x%PDF-1.7\n%%EOF"),
	} {
		_, err := file.Normalise(bad, rule)
		require.ErrorIs(t, err, file.ErrUnsupportedType, name)
	}
	big := append(append([]byte("%PDF-"), make([]byte, file.EmployeeMaxBytes)...), "%%EOF"...)
	_, err = file.Normalise(big, rule)
	require.ErrorIs(t, err, file.ErrTooLarge)

	author := file.Author{MembershipID: memberid.ID(uuid.NewString())}
	tid := tenancy.ID(uuid.NewString())
	f, err := file.New(file.ID(uuid.NewString()), tid, file.PurposeEmployee, got, "pan.pdf", author, time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Equal(t, "t/"+tid.String()+"/files/"+f.ID().String()+".pdf", f.ObjectKey())
	_, err = file.New(file.ID(uuid.NewString()), tid, file.PurposeSignature, got, "s.pdf", author, time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	require.ErrorIs(t, err, file.ErrInvalid)
}
