package readtools

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRewrittenCommitsNeverShowMergeBasePatches(t *testing.T) {
	for _, test := range []struct {
		status, common string
		ahead, behind  int
	}{
		{"behind", current, 0, 2}, {"diverged", ancestor, 1, 7},
	} {
		a := comparisonAPI(t)
		a.compare.Common.SHA = test.common
		a.compare.Ahead, a.compare.Behind = ptrInt(test.ahead), ptrInt(test.behind)
		a.compare.Status = test.status
		r := a.run(pinned(`"path":"new.go"`))
		if r.Outcome != rewrittenHistory || r.Comparison == nil || r.Comparison.Relation != test.status ||
			r.Comparison.Common != test.common || r.Comparison.Changes != nil || strings.Contains(r.text(), "new.go") {
			t.Fatal(r)
		}
	}
	for _, code := range []int{404, 422} {
		a := comparisonAPI(t)
		a.override = func(path string) (int, error) {
			if strings.Contains(path, "/compare/") {
				return code, errors.New("remote details")
			}
			return 0, nil
		}
		r := a.run(reviewArgs)
		if r.Outcome != comparisonUnavailable || r.Comparison != nil || r.Review.ID != 27 || len(a.calls) != 7 {
			t.Fatal(r, a.calls)
		}
	}
}

func TestReviewComparisonRequiresConsistentCommitsAndFileMetadata(t *testing.T) {
	for _, mutate := range []func(*comparisonWire){
		func(w *comparisonWire) { w.Status = "identical" },
		func(w *comparisonWire) { w.Base.SHA = ancestor },
		func(w *comparisonWire) { w.Common.SHA = ancestor },
		func(w *comparisonWire) { w.Ahead = nil },
		func(w *comparisonWire) { w.Behind = nil },
		func(w *comparisonWire) { w.Ahead = ptrInt(0) },
		func(w *comparisonWire) { w.Behind = ptrInt(1) },
		func(w *comparisonWire) { w.Status = "behind"; w.Ahead = ptrInt(0); w.Behind = ptrInt(1) },
		func(w *comparisonWire) { w.Status = "diverged"; w.Behind = ptrInt(1) },
		func(w *comparisonWire) { w.Files = nil },
		func(w *comparisonWire) { w.Files = make([]reviewFileWire, 301) },
		func(w *comparisonWire) { w.Files = append(w.Files, w.Files[0]) },
		func(w *comparisonWire) { w.Files[0].Previous = "" },
		func(w *comparisonWire) { w.Files[0].Name = "../path" },
		func(w *comparisonWire) { w.Files[0].Name = "invalid\nfile" },
		func(w *comparisonWire) { w.Files[0].Additions = nil },
		func(w *comparisonWire) { w.Files[0].Deletions = ptrInt(-1) },
		func(w *comparisonWire) { w.Files[0].Status = "added" },
		func(w *comparisonWire) { w.Files[0].Status = "unexpected" },
	} {
		api := comparisonAPI(t)
		mutate(&api.compare)
		api.reject(reviewArgs, errReviewData)
	}
	api := comparisonAPI(t)
	api.compare.Files = []reviewFileWire{}
	r := api.run(reviewArgs)
	if r.Outcome != forwardChanges || r.Comparison.Changes.Observed != 0 || !r.Comparison.Changes.Complete || r.Comparison.Changes.Files == nil {
		t.Fatal(r)
	}
}

func fileSample(path string) reviewFileWire {
	return reviewFileWire{Name: path, Status: "added", Additions: ptrInt(7), Deletions: ptrInt(0)}
}

func TestReviewSingleFileAndRenameSelection(t *testing.T) {
	api := comparisonAPI(t)
	api.compare.Files = append(api.compare.Files, fileSample("image.bin"))
	for _, name := range []string{"old.go", "new.go"} {
		result := api.run(pinned(fmt.Sprintf(`"path":%q`, name)))
		changes := result.Comparison.Changes
		if changes.Selection != "path" || len(changes.Files) != 1 || changes.Observed != 2 || changes.Additions != 9 || changes.Deletions != 1 {
			t.Fatal(changes)
		}
		file := changes.Files[0]
		if file.Path != "new.go" || file.Previous != "old.go" || file.PatchState != "provided" || file.Patch != api.compare.Files[0].Patch {
			t.Fatal(file)
		}
	}
	missing := api.run(pinned(`"path":"missing"`)).Comparison.Changes
	if missing.Selection != "absent" || len(missing.Files) != 0 {
		t.Fatal(missing)
	}
	binary := api.run(pinned(`"path":"image.bin"`)).Comparison.Changes
	if binary.Selection != "path" || binary.Files[0].PatchState != "unavailable" || binary.Files[0].Patch != "" {
		t.Fatal(binary)
	}
	api.compare.Files = append(api.compare.Files, fileSample("old.go"))
	ambiguous := api.run(pinned(`"path":"old.go"`)).Comparison.Changes
	if ambiguous.Selection != "ambiguous_path" || len(ambiguous.Files) != 0 {
		t.Fatal(ambiguous)
	}
	api.reject(pinned(`"offset":3`), errReviewArgs)
}

func TestReviewCountsAreLowerBoundsAtTheGitHubCeiling(t *testing.T) {
	api := comparisonAPI(t)
	for i := 1; i < compareFileLimit; i++ {
		api.compare.Files = append(api.compare.Files, fileSample(fmt.Sprintf("file%03d", i)))
	}
	list := api.run(reviewArgs).Comparison.Changes
	if list.Complete || len(list.Files) != filesPerAnswer || list.Next != filesPerAnswer || list.Observed != 300 {
		t.Fatal(list)
	}
	absent := api.run(pinned(`"path":"missing"`)).Comparison.Changes
	if absent.Complete || absent.Selection != "not_in_returned_files" || len(absent.Files) != 0 {
		t.Fatal(absent)
	}
}

func TestReviewPatchBudgetIsBoundedAfterEncoding(t *testing.T) {
	for _, chunk := range []string{"a", "界", "🙂", "x\n\t\\\"", "<>&", strings.Repeat("\x00", 4)} {
		api := comparisonAPI(t)
		patch := strings.Repeat(chunk, PatchCap+1)
		api.compare.Files[0].Patch = patch
		got := api.run(pinned(`"path":"new.go"`))
		f := got.Comparison.Changes.Files[0]
		if f.PatchState != "truncated" || f.Patch == "" || len(f.Patch) > PatchCap || !utf8.ValidString(f.Patch) || !strings.HasPrefix(patch, f.Patch) {
			t.Fatalf("bad patch %q length %d", chunk, len(f.Patch))
		}
	}
}

// Check pagination against an independently sorted list, including long
// names whose JSON escaping makes the byte limit smaller than the row limit.
func TestReviewFilePageConservation(t *testing.T) {
	rng := rand.New(rand.NewPCG(2, 42487))
	for _, n := range []int{0, 1, 29, 30, 31, 108, 299, 300} {
		api := comparisonAPI(t)
		all := make([]reviewFileWire, 0, n)
		paths := make([]string, 0, n)
		var sums [2]int64
		for i := range n {
			path := fmt.Sprintf("%03d-%s.txt", i, strings.Repeat("<>&", rng.IntN(80)))
			f := fileSample(path)
			f.Additions = ptrInt(rng.IntN(100))
			f.Deletions = ptrInt(rng.IntN(100))
			sums[0] += int64(*f.Additions)
			sums[1] += int64(*f.Deletions)
			f.Patch = "do not expose this in a list"
			all = append(all, f)
			paths = append(paths, path)
		}
		api.compare.Files = all
		collected := []string{}
		offset := 0
		for page := 0; ; page++ {
			if page > n {
				t.Fatal("non-terminating file list")
			}
			rng.Shuffle(n, func(i, j int) { all[i], all[j] = all[j], all[i] })
			r := api.run(pinned(fmt.Sprintf(`"offset":%d`, offset)))
			changes := r.Comparison.Changes
			if changes.Observed != n || changes.Complete != (n < 300) || changes.Offset != offset || len(changes.Files) > filesPerAnswer ||
				changes.Additions != sums[0] || changes.Deletions != sums[1] || strings.Contains(r.text(), "do not expose") {
				t.Fatal(n, page, changes)
			}
			for _, f := range changes.Files {
				collected = append(collected, f.Path)
			}
			if changes.Next == 0 {
				break
			}
			if changes.Next <= offset || changes.Next != len(collected) {
				t.Fatal("offset", offset, changes.Next)
			}
			offset = changes.Next
		}
		if !slices.Equal(paths, collected) {
			t.Fatalf("%d paths, saw %d", n, len(collected))
		}
	}
}
