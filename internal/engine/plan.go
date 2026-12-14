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
	// Only, when set, restricts the run to these asset keys: the files the
	// user picked. A picked file is copied even if its kind is not selected
	// or it was deleted from the library before.
	Only map[string]bool
}

// DefaultChunk balances throughput against the cost of a retried request.
const DefaultChunk = 4 << 20

// What Decide says about each camera file. Every value except Copy is also
// a skip reason reported by Plan.
const (
	Copy          = "copy"
	SkipPresent   = "already in library"
	SkipDeleted   = "deleted from library"
	SkipDuplicate = "same file on another card"
	SkipKind      = "kind not selected"
	SkipNotPicked = "not picked"
	SkipLimit     = "over the limit for this run"
)

// Decision is what a run does with one camera file.
type Decision struct {
	Item
	Action string // Copy or a Skip reason
	Path   string // library path when the file is already there
}

// Decide says what to do with each camera file. It is a pure function of
// the camera listing and the library state; the result is in listing order.
func Decide(items []Item, st *library.Status, opt Options) []Decision {
	out := make([]Decision, len(items))
	queued := map[string]bool{}
	for i, it := range items {
		d := Decision{Item: it}
		present := st.Present[it.Key]
		picked := opt.Only != nil && opt.Only[it.Key]
		switch {
		case present.Key != "" && present.Size == int64(it.Entry.Size):
			d.Action, d.Path = SkipPresent, present.Path
		case opt.Only != nil && !picked:
			d.Action = SkipNotPicked
		case !picked && len(opt.Kinds) > 0 && !opt.Kinds[it.ID.Kind]:
			d.Action = SkipKind
		case !picked && st.Missing[it.Key].Key != "" && !opt.RestoreMissing:
			d.Action = SkipDeleted
		case queued[it.Key]:
			d.Action = SkipDuplicate
		default:
			queued[it.Key] = true
			d.Action = Copy
		}
		out[i] = d
	}
	return out
}

// Plan decides which camera files to copy, newest captures first, and
// counts the others by reason.
func Plan(items []Item, st *library.Status, opt Options) (jobs []Item, skipped map[string]int) {
	jobs, skipped, _ = plan(items, st, opt)
	return jobs, skipped
}

func plan(items []Item, st *library.Status, opt Options) (jobs []Item, skipped map[string]int, all []Decision) {
	skipped = map[string]int{}
	all = Decide(items, st, opt)
	for _, d := range all {
		if d.Action == Copy {
			jobs = append(jobs, d.Item)
		} else {
			skipped[d.Action]++
		}
	}
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].Captured().After(jobs[j].Captured()) })
	if opt.Limit > 0 && len(jobs) > opt.Limit {
		skipped[SkipLimit] = len(jobs) - opt.Limit
		jobs = jobs[:opt.Limit]
	}
	return jobs, skipped, all
}

// Captured is the capture time from the file, or the listing's hint.
func (it Item) Captured() time.Time {
	if !it.ID.Captured.IsZero() {
		return it.ID.Captured
	}
	return it.Entry.Hint
}
