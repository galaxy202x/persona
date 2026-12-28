package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// validSkeleton is a minimal valid format-1 file with one flow, stored values and a rollup. Every malformed case
// below is one targeted mutation of it, and the positive control proves the unmutated bytes load.
const validSkeleton = `{"format":1,"seq":2,"spaces":[{"id":"home","name":"家","types":[{"key":"task","name":"任务","flow":[{"name":"待办","phase":"todo"},{"name":"完成","phase":"done"}],"props":[{"key":"num","name":"数","kind":"number"},{"key":"rel","name":"关","kind":"relation","target":"task"},{"key":"total","name":"合计","kind":"rollup","via":"rel","op":"count"}],"views":[{"name":"列表","kind":"list"}]}],"entities":[{"id":"e1","type":"task","title":"一","status":"待办","values":{"num":1.5},"created":"2026-12-01T00:00:00Z","updated":"2026-12-01T00:00:00Z"},{"id":"e2","type":"task","title":"二","status":"完成","created":"2026-12-01T00:00:00Z","updated":"2026-12-01T00:00:00Z"}]}]}`

// mutateSkeleton replaces exactly one fragment, failing the test when the anchor is missing.
func mutateSkeleton(t *testing.T, old, new string) string {
	t.Helper()
	if !strings.Contains(validSkeleton, old) {
		t.Fatalf("skeleton anchor %q not found", old)
	}
	return strings.Replace(validSkeleton, old, new, 1)
}

// TestMalformedStatesFailClosedAndRecover checks that every semantically invalid file is refused by both View and
// Update with its path in the error, is never overwritten, leaves no temporary file, and recovers once repaired.
func TestMalformedStatesFailClosedAndRecover(t *testing.T) {
	// Positive control: the unmutated skeleton must load and update.
	t.Run("positive control", func(t *testing.T) {
		s, dir := newStore(t, false)
		setFile(t, dir, validSkeleton)
		if err := s.View(func(b *kernel.Base) error {
			if b.Seq != 2 || len(b.Spaces) != 1 || b.Spaces[0].Name != "家" || len(b.Spaces[0].Entities) != 2 {
				t.Fatalf("unexpected loaded base: %+v", b)
			}
			return nil
		}); err != nil {
			t.Fatalf("valid skeleton refused: %v", err)
		}
		if err := s.Update(func(b *kernel.Base, _ time.Time) error { b.Seq++; return nil }); err != nil {
			t.Fatalf("valid skeleton update: %v", err)
		}
		assertNoTempFiles(t, dir)
	})

	cases := []struct {
		name string
		raw  string
	}{
		{"unknown field in space", mutateSkeleton(t, `"id":"home"`, `"id":"home","bogus":1`)},
		{"unknown field in type", mutateSkeleton(t, `"key":"task"`, `"key":"task","bogus":1`)},
		{"unknown field in prop", mutateSkeleton(t, `"key":"num"`, `"key":"num","bogus":1`)},
		{"unknown field in entity", mutateSkeleton(t, `"id":"e1"`, `"id":"e1","bogus":1`)},
		{"duplicate entity id", mutateSkeleton(t, `"id":"e2"`, `"id":"e1"`)},
		{"status outside flow", mutateSkeleton(t, `"status":"完成"`, `"status":"没有"`)},
		{"missing status on flow type", mutateSkeleton(t, `"status":"完成",`, ``)},
		{"dangling relation", mutateSkeleton(t, `"num":1.5`, `"num":1.5,"rel":"missing"`)},
		{"relation to itself", mutateSkeleton(t, `"num":1.5`, `"num":1.5,"rel":"e1"`)},
		{"unknown value key", mutateSkeleton(t, `"num":1.5`, `"num":1.5,"nope":1`)},
		{"value of the wrong type", mutateSkeleton(t, `"num":1.5`, `"num":"很多"`)},
		{"stored rollup value", mutateSkeleton(t, `"num":1.5`, `"num":1.5,"total":2`)},
		{"padded title", mutateSkeleton(t, `"title":"一"`, `"title":" 一 "`)},
		{"empty title", mutateSkeleton(t, `"title":"一"`, `"title":""`)},
		{"unknown entity type", mutateSkeleton(t, `"type":"task","title":"一"`, `"type":"nope","title":"一"`)},
		{"prop shadows builtin", mutateSkeleton(t, `"key":"num"`, `"key":"title"`)},
		{"flow with one stage", mutateSkeleton(t, `"flow":[{"name":"待办","phase":"todo"},{"name":"完成","phase":"done"}]`, `"flow":[{"name":"待办","phase":"todo"}]`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := newStore(t, false)
			setFile(t, dir, tc.raw)
			err := s.View(func(*kernel.Base) error { return nil })
			if err == nil || !strings.Contains(err.Error(), fileName) {
				t.Fatalf("View error = %v, want a refusal naming %s", err, fileName)
			}
			err = s.Update(func(*kernel.Base, time.Time) error { return nil })
			if err == nil || !strings.Contains(err.Error(), fileName) {
				t.Fatalf("Update error = %v, want a refusal naming %s", err, fileName)
			}
			if got := string(fileBytes(t, dir)); got != tc.raw {
				t.Fatalf("refused file was overwritten")
			}
			assertNoTempFiles(t, dir)

			// Repairing the file makes the store usable again.
			setFile(t, dir, validSkeleton)
			if err := s.View(func(b *kernel.Base) error {
				if b.Seq != 2 {
					return errors.New("unexpected seq after recovery")
				}
				return nil
			}); err != nil {
				t.Fatalf("View after repair: %v", err)
			}
			if err := s.Update(func(b *kernel.Base, _ time.Time) error {
				b.Spaces[0].Name = "书房"
				return nil
			}); err != nil {
				t.Fatalf("Update after repair: %v", err)
			}
			if got := spaceName(t, s); got != "书房" {
				t.Fatalf("name after repair = %q, want 书房", got)
			}
			assertNoTempFiles(t, dir)
		})
	}
}

// TestCachedStateInvalidatedByForeignCorruption warms the cache, corrupts the file behind the store and checks that
// View refuses instead of serving stale state; restoring a different valid file reloads it.
func TestCachedStateInvalidatedByForeignCorruption(t *testing.T) {
	s, dir := newStore(t, false)
	setFile(t, dir, validSkeleton)
	var first *kernel.Base
	if err := s.View(func(b *kernel.Base) error { first = b; return nil }); err != nil {
		t.Fatal(err)
	}
	corrupt := mutateSkeleton(t, `"title":"一"`, `"title":" 一 "`)
	setFile(t, dir, corrupt)
	if err := s.View(func(*kernel.Base) error { return nil }); err == nil {
		t.Fatal("View served a stale cache after foreign corruption")
	}
	if err := s.Update(func(*kernel.Base, time.Time) error { return nil }); err == nil {
		t.Fatal("Update accepted a corrupt file")
	}
	if got := string(fileBytes(t, dir)); got != corrupt {
		t.Fatal("corrupt file was overwritten")
	}
	repaired := mutateSkeleton(t, `"name":"家"`, `"name":"书房"`)
	setFile(t, dir, repaired)
	var second *kernel.Base
	if err := s.View(func(b *kernel.Base) error {
		second = b
		if b.Spaces[0].Name != "书房" {
			return errors.New("did not reload the repaired file")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatal("View reused the pre-corruption cache pointer")
	}
	assertNoTempFiles(t, dir)
}

// TestViewNormalizesWithoutRewritingFile checks that loading canonicalizes in-memory values without touching the
// file bytes, and that a later Update persists the canonical form.
func TestViewNormalizesWithoutRewritingFile(t *testing.T) {
	s, dir := newStore(t, false)
	raw := mutateSkeleton(t, `"num":1.5`, `"num":" 1.5 ","rel":["e2"]`)
	setFile(t, dir, raw)
	if err := s.View(func(b *kernel.Base) error {
		var e *kernel.Entity
		for _, cand := range b.Spaces[0].Entities {
			if cand != nil && cand.ID == "e1" {
				e = cand
			}
		}
		if e == nil {
			t.Fatal("entity e1 missing")
		}
		if v, ok := e.Values["num"].(float64); !ok || v != 1.5 {
			t.Fatalf("normalized num = %#v, want 1.5", e.Values["num"])
		}
		rel, ok := e.Values["rel"].([]string)
		if !ok || len(rel) != 1 || rel[0] != "e2" {
			t.Fatalf("normalized rel = %#v, want [e2]", e.Values["rel"])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := string(fileBytes(t, dir)); got != raw {
		t.Fatal("View rewrote the stored file")
	}
	if err := s.Update(func(b *kernel.Base, _ time.Time) error { b.Seq = 3; return nil }); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Spaces []struct {
			Entities []struct {
				ID     string         `json:"id"`
				Values map[string]any `json:"values"`
			} `json:"entities"`
		} `json:"spaces"`
	}
	if err := json.Unmarshal(fileBytes(t, dir), &doc); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range doc.Spaces[0].Entities {
		if e.ID != "e1" {
			continue
		}
		found = true
		if v, ok := e.Values["num"].(float64); !ok || v != 1.5 {
			t.Fatalf("persisted num = %#v, want a canonical JSON number", e.Values["num"])
		}
	}
	if !found {
		t.Fatal("e1 missing from persisted document")
	}
	assertNoTempFiles(t, dir)
}

// TestDecodeRefusesEmptyAndTrailingFiles checks the decode boundary directly for bytes that carry no valid state.
func TestDecodeRefusesEmptyAndTrailingFiles(t *testing.T) {
	name := filepath.Join("data", fileName)
	for _, raw := range []string{"", "   ", "null", "{}", validSkeleton + "x"} {
		if _, err := decode(name, []byte(raw), true); err == nil {
			t.Errorf("decode accepted %q", raw)
		}
	}
	if b, err := decode(name, nil, false); err != nil || b.Format != 1 || len(b.Spaces) != 0 {
		t.Errorf("decode of missing content = %+v, %v", b, err)
	}
}
