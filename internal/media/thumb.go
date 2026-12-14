package media

import (
	"errors"
	"io"
	"os"
)

// ErrNoThumbnail means the file carries no embedded thumbnail nivue can use.
var ErrNoThumbnail = errors.New("media: no embedded thumbnail")

const maxThumb = 512 << 10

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
	head = head[:n]

	var t *tiff
	var ifd map[uint16]entry
	switch Sniff(head) {
	case NEF:
		tt, first, err := newTIFF(head, 0)
		if err != nil {
			return nil, err
		}
		m, _, ok := tt.ifd(first)
		if !ok {
			return nil, ErrNoThumbnail
		}
		t, ifd = tt, m
	case JPG:
		base := jpegExifBase(head)
		if base < 0 {
			return nil, ErrNoThumbnail
		}
		tt, first, err := newTIFF(head, base)
		if err != nil {
			return nil, err
		}
		_, next, ok := tt.ifd(first)
		if !ok {
			return nil, ErrNoThumbnail
		}
		m, _, ok := tt.ifd(next)
		if !ok {
			return nil, ErrNoThumbnail
		}
		t, ifd = tt, m
	default:
		return nil, ErrNoThumbnail
	}

	off, ok1 := t.uint(ifd, 0x0201)
	length, ok2 := t.uint(ifd, 0x0202)
	if !ok1 || !ok2 || length == 0 || length > maxThumb {
		return nil, ErrNoThumbnail
	}
	b := make([]byte, length)
	if _, err := f.ReadAt(b, int64(t.base)+int64(off)); err != nil {
		return nil, err
	}
	if len(b) < 3 || b[0] != 0xFF || b[1] != 0xD8 {
		return nil, ErrNoThumbnail
	}
	return b, nil
}
