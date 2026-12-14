// Package engine copies new files from a camera into a library.
package engine

import (
	"sort"
	"time"

	"github.com/Klinola/nivue/internal/camera"
	"github.com/Klinola/nivue/internal/library"
	"github.com/Klinola/nivue/internal/media"
)

// Item is a camera file with its identity resolved.
type Item struct {
	Entry camera.Entry
	ID    media.Identity
	Key   string
}

// Options controls what a run copies.
type Options struct {
	// Kinds limits the file kinds copied. Empty means all.
	Kinds map[media.Kind]bool
	// RestoreMissing copies again files that were synced before and have
	// since been deleted from the library. Off by default, so pictures culled
	// in the library do not come back.
	RestoreMissing bool
	// Chunk is the size of each ranged read. 0 means DefaultChunk.
	Chunk uint64
	// Limit caps the number of files copied in one run. 0 means no limit.
	Limit int
	// DryRun stops after planning.
	DryRun bool
}

// DefaultChunk balances throughput against the cost of a retried request.
const DefaultChunk = 4 << 20

// Skip reasons reported by Plan.
const (
	SkipPresent   = "already in library"
	SkipDeleted   = "deleted from library"
	SkipDuplicate = "same file on another card"
	SkipKind      = "kind not selected"
)

// Plan decides which camera files to copy. It is a pure function of the
// camera listing and the library state, newest captures first.
func Plan(items []Item, st *library.Status, opt Options) (jobs []Item, skipped map[string]int) {
	skipped = map[string]int{}
	queued := map[string]bool{}
	for _, it := range items {
		switch {
		case len(opt.Kinds) > 0 && !opt.Kinds[it.ID.Kind]:
			skipped[SkipKind]++
		case st.Present[it.Key].Key != "" && st.Present[it.Key].Size == int64(it.Entry.Size):
			skipped[SkipPresent]++
		case st.Missing[it.Key].Key != "" && !opt.RestoreMissing:
			skipped[SkipDeleted]++
		case queued[it.Key]:
			skipped[SkipDuplicate]++
		default:
			queued[it.Key] = true
			jobs = append(jobs, it)
		}
	}
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].Captured().After(jobs[j].Captured()) })
	if opt.Limit > 0 && len(jobs) > opt.Limit {
		skipped["over the limit for this run"] = len(jobs) - opt.Limit
		jobs = jobs[:opt.Limit]
	}
	return jobs, skipped
}

// Captured is the capture time from the file, or the listing's hint.
func (it Item) Captured() time.Time {
	if !it.ID.Captured.IsZero() {
		return it.ID.Captured
	}
	return it.Entry.Hint
}
