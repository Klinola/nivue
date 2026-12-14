package media

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSamples runs Identify and Verify on real camera files when
// NIVUE_SAMPLES names a directory of them. Samples are not committed because
// they carry serial numbers.
func TestSamples(t *testing.T) {
	dir := os.Getenv("NIVUE_SAMPLES")
	if dir == "" {
		t.Skip("NIVUE_SAMPLES not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		head := b[:min(len(b), HeaderSize)]
		id, err := Identify(head)
		t.Logf("%s: %+v key=%s err=%v", filepath.Base(f), id, id.Key(uint64(len(b))), err)
		if id.Kind == NEF || id.Kind == JPG {
			if len(b) > HeaderSize {
				if err := Verify(f, id.Kind); err != nil {
					t.Errorf("%s: verify: %v", f, err)
				}
			}
		}
	}
}

func TestSampleTruncated(t *testing.T) {
	f := os.Getenv("NIVUE_TRUNCATED_NEF")
	if f == "" {
		t.Skip("NIVUE_TRUNCATED_NEF not set")
	}
	if err := Verify(f, NEF); err == nil {
		t.Fatal("truncated NEF passed")
	} else {
		t.Log(err)
	}
}
