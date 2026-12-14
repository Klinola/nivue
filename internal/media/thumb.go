package media

import (
	"errors"
	"io"
	"os"
)

// ErrNoThumbnail means the file carries no embedded thumbnail nivue can use.
var ErrNoThumbnail = errors.New("media: no embedded thumbnail")

const maxThumb = 512 << 10

// ThumbnailAt finds the embedded preview from a file's first bytes (see
// HeaderSize) and returns its absolute offset and length in the file, so the
// caller can read just that range, locally or from a camera.
func ThumbnailAt(head []byte) (off, length int64, err error) {
	var t *tiff
	var ifd map[uint16]entry
	switch Sniff(head) {
	case NEF:
		tt, first, err := newTIFF(head, 0)
		if err != nil {
			return 0, 0, err
		}
		m, _, ok := tt.ifd(first)
		if !ok {
			return 0, 0, ErrNoThumbnail
		}
		t, ifd = tt, m
	case JPG:
		base := jpegExifBase(head)
		if base < 0 {
			return 0, 0, ErrNoThumbnail
		}
		tt, first, err := newTIFF(head, base)
		if err != nil {
			return 0, 0, err
		}
		_, next, ok := tt.ifd(first)
		if !ok {
			return 0, 0, ErrNoThumbnail
		}
		m, _, ok := tt.ifd(next)
		if !ok {
			return 0, 0, ErrNoThumbnail
		}
		t, ifd = tt, m
	default:
		return 0, 0, ErrNoThumbnail
	}
	o, ok1 := t.uint(ifd, 0x0201)
	n, ok2 := t.uint(ifd, 0x0202)
	if !ok1 || !ok2 || n == 0 || n > maxThumb {
		return 0, 0, ErrNoThumbnail
	}
	return int64(t.base) + int64(o), int64(n), nil
}

// IsJPEG reports whether b starts like a JPEG stream.
func IsJPEG(b []byte) bool { return len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 }

// Thumbnail returns the small JPEG preview a camera embeds in a file: the
// IFD0 thumbnail of a NEF, or the EXIF IFD1 thumbnail of a JPEG (about
// 160×120 on Nikon bodies). No decoding is needed to show it.
func Thumbnail(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, HeaderSize)
	n, err := io.ReadFull(f, head)
	if err != nil && n == 0 {
		return nil, err
	}
	off, length, err := ThumbnailAt(head[:n])
	if err != nil {
		return nil, err
	}
	b := make([]byte, length)
	if _, err := f.ReadAt(b, off); err != nil {
		return nil, err
	}
	if !IsJPEG(b) {
		return nil, ErrNoThumbnail
	}
	return b, nil
}
