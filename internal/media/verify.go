package media

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

// Verify checks that a downloaded file is structurally complete: every data
// range a TIFF/NEF references lies inside the file, a JPEG ends with its EOI
// marker, and the top-level boxes of a MOV/MP4/HEIF add up to the file size.
// It does not prove the bytes are right; the camera offers no checksum.
func Verify(path string, kind Kind) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	size := st.Size()
	switch kind {
	case NEF:
		return verifyTIFF(f, size)
	case JPG:
		return verifyJPEG(f, size)
	case MOV, MP4, HIF:
		return verifyBMFF(f, size)
	}
	return fmt.Errorf("media: cannot verify kind %q", kind)
}

func verifyJPEG(f *os.File, size int64) error {
	if size < 4 {
		return fmt.Errorf("media: JPEG too short")
	}
	var tail [2]byte
	if _, err := f.ReadAt(tail[:], size-2); err != nil {
		return err
	}
	if tail != [2]byte{0xFF, 0xD9} {
		return fmt.Errorf("media: JPEG does not end with EOI (truncated?)")
	}
	return nil
}

// verifyTIFF walks IFD0, its chain and SubIFDs. The IFD structures sit near
// the start of a NEF, so only a prefix is read; data ranges are checked
// against the file size.
func verifyTIFF(f *os.File, size int64) error {
	head := make([]byte, min(size, 4<<20))
	if _, err := io.ReadFull(f, head); err != nil {
		return err
	}
	t, first, err := newTIFF(head, 0)
	if err != nil {
		return err
	}
	var maxEnd uint64
	ranges := 0
	var walk func(off uint32, depth int) error
	walk = func(off uint32, depth int) error {
		for n := 0; off != 0 && n < 16; n++ {
			m, next, ok := t.ifd(off)
			if !ok {
				return fmt.Errorf("media: IFD at %d outside header", off)
			}
			pairs := [][2]uint16{{0x0111, 0x0117}, {0x0201, 0x0202}} // strips, JPEG
			for _, p := range pairs {
				offs, lens := t.uints(m, p[0]), t.uints(m, p[1])
				for i := range min(len(offs), len(lens)) {
					maxEnd = max(maxEnd, uint64(offs[i])+uint64(lens[i]))
					ranges++
				}
			}
			if depth < 2 {
				for _, sub := range t.uints(m, 0x014A) {
					if err := walk(sub, depth+1); err != nil {
						return err
					}
				}
			}
			off = next
		}
		return nil
	}
	if err := walk(first, 0); err != nil {
		return err
	}
	if ranges == 0 {
		return fmt.Errorf("media: TIFF has no image data")
	}
	if maxEnd > uint64(size) {
		return fmt.Errorf("media: image data ends at %d but file is %d bytes (truncated)", maxEnd, size)
	}
	return nil
}

func verifyBMFF(f *os.File, size int64) error {
	var hdr [16]byte
	var p int64
	for p < size {
		if size-p < 8 {
			return fmt.Errorf("media: %d stray bytes at end", size-p)
		}
		if _, err := f.ReadAt(hdr[:8], p); err != nil {
			return err
		}
		box := int64(binary.BigEndian.Uint32(hdr[:]))
		switch box {
		case 0:
			return nil // extends to end of file
		case 1:
			if _, err := f.ReadAt(hdr[8:16], p+8); err != nil {
				return err
			}
			box = int64(binary.BigEndian.Uint64(hdr[8:]))
		}
		if box < 8 {
			return fmt.Errorf("media: bad box size %d at %d", box, p)
		}
		p += box
	}
	if p != size {
		return fmt.Errorf("media: boxes end at %d but file is %d bytes (truncated)", p, size)
	}
	return nil
}
