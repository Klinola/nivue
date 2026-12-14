package main

import (
	"testing"
	"time"

	"github.com/Klinola/nivue/internal/camera"
	"github.com/Klinola/nivue/internal/engine"
	"github.com/Klinola/nivue/internal/media"
)

func TestCardList(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 14, h, m, 0, 0, time.Local) }
	dec := func(key string, kind media.Kind, shutter uint32, when time.Time, action, path string) engine.Decision {
		return engine.Decision{
			Item:   engine.Item{Key: key, ID: media.Identity{Kind: kind, Serial: "1", Shutter: shutter, Captured: when}, Entry: camera.Entry{Size: 10}},
			Action: action, Path: path,
		}
	}
	derived := dec("d", media.JPG, 10, at(9, 0), engine.Copy, "")
	derived.ID.Modified = at(9, 5)
	all := []engine.Decision{
		dec("n10", media.NEF, 10, at(9, 0), engine.SkipPresent, "x/10.NEF"),
		dec("j10", media.JPG, 10, at(9, 0), engine.Copy, ""),
		derived,
		dec("j11", media.JPG, 11, at(9, 30), engine.SkipDeleted, ""),
		dec("m1", media.MOV, 0, at(14, 0), engine.SkipKind, ""), // more than 90 min later
	}
	got := cardList(all, map[string]bool{"j11": true}, time.Now())
	if len(got.Shoots) != 2 {
		t.Fatalf("shoots %d", len(got.Shoots))
	}
	if s := got.Shoots[0]; len(s.Shots) != 1 || s.Shots[0].State != "excluded" {
		t.Fatalf("afternoon %+v", s)
	}
	morning := got.Shoots[1]
	byID := map[string]CardShot{}
	for _, sh := range morning.Shots {
		byID[sh.Kinds+"/"+sh.State] = sh
	}
	pair, ok := byID["NEF+JPG/new"]
	if !ok || len(pair.Keys) != 2 || pair.Thumb != "n10" {
		t.Fatalf("pair %+v (%v)", pair, byID)
	}
	if d, ok := byID["JPG/new"]; !ok || !d.Derived {
		t.Fatalf("derivative not separate: %v", byID)
	}
	if _, ok := byID["JPG/picked"]; !ok {
		t.Fatalf("picked shot: %v", byID)
	}
	if morning.New != 2 {
		t.Fatalf("new %d", morning.New)
	}
}
