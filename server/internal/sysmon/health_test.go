package sysmon

import (
	"math"
	"math/big"
	"reflect"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

const gib = int64(1) << 30

// A disk is low under 2 GiB free (a tenth of a small one) and full under 512 MiB (1/40); a read-only one never is.
func TestDiskProblemThresholds(t *testing.T) {
	for _, c := range []struct {
		name        string
		used, total int64
		readOnly    bool
		want        string // "" none, else the severity
	}{
		{"plenty", 100 * gib, 500 * gib, false, ""},
		{"just at 2 GiB free", 498 * gib, 500 * gib, false, ""},
		{"under 2 GiB free", 498*gib + 1, 500 * gib, false, proto.ProblemWarning},
		{"at 512 MiB free", 500*gib - 512<<20, 500 * gib, false, proto.ProblemWarning},
		{"under 512 MiB free", 500*gib - 512<<20 + 1, 500 * gib, false, proto.ProblemCritical},
		{"completely full", 500 * gib, 500 * gib, false, proto.ProblemCritical},
		{"a small tmpfs with a tenth free", 900 << 20, 1000 << 20, false, ""},
		{"a small tmpfs under a tenth free", 901 << 20, 1000 << 20, false, proto.ProblemWarning},
		{"a small tmpfs under 1/40 free", 976 << 20, 1000 << 20, false, proto.ProblemCritical},
		{"read-only and full", 10 * gib, 10 * gib, true, ""},
		{"nothing read", 0, 0, false, ""},
	} {
		p, ok := diskProblem(diskReading{mount: "/", used: c.used, total: c.total, readOnly: c.readOnly}, []string{proto.DiskHoldsSystem})
		got := ""
		if ok {
			got = p.Severity
			if p.Kind != proto.ProblemDisk || p.Used != c.used || p.Limit != c.total || p.Mount != "/" {
				t.Errorf("%s: %+v", c.name, p)
			}
		}
		if got != c.want {
			t.Errorf("%s: severity %q, want %q", c.name, got, c.want)
		}
	}
}

// Processes are a problem from 90% and critical at the limit; open files critical from 98%; no limit is no problem.
func TestCountProblemThresholds(t *testing.T) {
	for _, c := range []struct {
		kind        proto.MachineProblemKind
		used, limit int64
		want        string
	}{
		{proto.ProblemProcesses, 2399, 2666, ""},
		{proto.ProblemProcesses, 2400, 2666, proto.ProblemWarning},
		{proto.ProblemProcesses, 2665, 2666, proto.ProblemWarning},
		{proto.ProblemProcesses, 2666, 2666, proto.ProblemCritical},
		{proto.ProblemProcesses, 2669, 2666, proto.ProblemCritical},
		{proto.ProblemProcesses, 5, 0, ""},
		{proto.ProblemOpenFiles, 9215, 10240, ""},
		{proto.ProblemOpenFiles, 9216, 10240, proto.ProblemWarning},
		{proto.ProblemOpenFiles, 10035, 10240, proto.ProblemWarning},
		{proto.ProblemOpenFiles, 10036, 10240, proto.ProblemCritical},
	} {
		p, ok := countProblem(c.kind, limitReading{used: c.used, limit: c.limit})
		got := ""
		if ok {
			got = p.Severity
		}
		if got != c.want {
			t.Errorf("%s %d/%d: %q, want %q", c.kind, c.used, c.limit, got, c.want)
		}
	}
}

// The parent holding the most ended processes is named from 50 of them on, not below.
func TestProcessesCulprit(t *testing.T) {
	p, _ := countProblem(proto.ProblemProcesses, limitReading{used: 2666, limit: 2666, culprit: "Helper", culpritCount: 900})
	if p.Culprit != "Helper" || p.CulpritCount != 900 {
		t.Fatalf("culprit not named: %+v", p)
	}
	p, _ = countProblem(proto.ProblemProcesses, limitReading{used: 2666, limit: 2666, culprit: "Helper", culpritCount: 49})
	if p.Culprit != "" || p.CulpritCount != 0 {
		t.Fatalf("named below 50: %+v", p)
	}
	name, n := culpritOf(map[int]int{40: 3, 12: 7, 9: 7}, map[int]string{9: "a", 12: "b", 40: "c"})
	if name != "a" || n != 7 {
		t.Fatalf("culpritOf = %q %d, want the lowest pid of the most", name, n)
	}
	if name, n := culpritOf(nil, nil); name != "" || n != 0 {
		t.Fatalf("no zombies: %q %d", name, n)
	}
}

// The tighter of two limits is the one nearer its own; a reading without a limit never wins, and the culprit found
// by the one that walked the processes stays.
func TestTighter(t *testing.T) {
	user := limitReading{used: 100, limit: 60000, culprit: "x", culpritCount: 70}
	cg := limitReading{used: 4800, limit: 4915}
	got := tighter(user, cg)
	if got.used != 4800 || got.limit != 4915 || got.culprit != "x" || got.culpritCount != 70 {
		t.Fatalf("tighter = %+v", got)
	}
	if got := tighter(limitReading{used: 10, limit: 20}, limitReading{used: 5000}); got.limit != 20 {
		t.Fatalf("a limitless reading won: %+v", got)
	}
	if got := tighter(limitReading{used: 10}, limitReading{used: 3, limit: 4}); got.limit != 4 {
		t.Fatalf("the only limit lost: %+v", got)
	}
}

// One disk holding several paths is one problem naming all they hold, in the paths' order; a disk with room and an
// unreadable path add nothing; processes and open files follow the disks.
func TestHealthReadsEachDiskOnce(t *testing.T) {
	disks := map[string]diskReading{
		"/home/u/.persona": {dev: 1, mount: "/", used: 99*gib + 3*gib/4, total: 100 * gib},
		"/home/u":          {dev: 1, mount: "/", used: 99*gib + 3*gib/4, total: 100 * gib},
		"/":                {dev: 1, mount: "/", used: 99*gib + 3*gib/4, total: 100 * gib},
		"/tmp":             {dev: 2, mount: "/tmp", used: 1 << 20, total: 8 * gib},
		"/data/ws":         {dev: 3, mount: "/data", used: 4000 * gib, total: 4000*gib + 100<<20},
	}
	r := healthReader{
		disk: func(dir string) (diskReading, bool) { d, ok := disks[dir]; return d, ok },
		procs: func() (limitReading, bool) {
			return limitReading{used: 4915, limit: 4915, culprit: "agentd", culpritCount: 312}, true
		},
		files: func() (limitReading, bool) { return limitReading{used: 12, limit: 1 << 20}, true },
	}
	got := r.read([]HealthPath{
		{"/home/u/.persona", proto.DiskHoldsPersona},
		{"/data/ws", proto.DiskHoldsWorkspace},
		{"/home/u", proto.DiskHoldsHome},
		{"/gone", proto.DiskHoldsWorkspace},
		{"/tmp", proto.DiskHoldsTemp},
		{"/", proto.DiskHoldsSystem},
		{"", proto.DiskHoldsTemp},
	})
	want := []proto.MachineProblem{
		{Kind: proto.ProblemDisk, Severity: proto.ProblemCritical, Used: 99*gib + 3*gib/4, Limit: 100 * gib, Mount: "/",
			Holds: []string{proto.DiskHoldsPersona, proto.DiskHoldsHome, proto.DiskHoldsSystem}},
		{Kind: proto.ProblemDisk, Severity: proto.ProblemCritical, Used: 4000 * gib, Limit: 4000*gib + 100<<20, Mount: "/data",
			Holds: []string{proto.DiskHoldsWorkspace}},
		{Kind: proto.ProblemProcesses, Severity: proto.ProblemCritical, Used: 4915, Limit: 4915, Culprit: "agentd", CulpritCount: 312},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("read =\n%+v\nwant\n%+v", got, want)
	}
	if got := (healthReader{}).read([]HealthPath{{"/", proto.DiskHoldsSystem}}); len(got) != 0 {
		t.Fatalf("no readers, problems: %+v", got)
	}
}

func TestCountProblemLargeLimitsNoOverflow(t *testing.T) {
	const limit2e17 = int64(200_000_000_000_000_000)      // > math.MaxInt64/49
	const limit90OfMax = int64(8_301_034_833_169_298_226) // ceil(0.9 * (math.MaxInt64 - 1))
	const limit98OfMax = int64(9_038_904_596_117_680_290) // ceil(0.98 * (math.MaxInt64 - 1))

	for _, c := range []struct {
		name        string
		kind        proto.MachineProblemKind
		used, limit int64
		want        string
	}{
		{"huge limit low procs", proto.ProblemProcesses, 1, 1 << 60, ""},
		{"huge limit low open files", proto.ProblemOpenFiles, 1, 1 << 60, ""},
		{"max-1 limit low open files", proto.ProblemOpenFiles, 10, math.MaxInt64 - 1, ""},
		{"max-1 limit low procs", proto.ProblemProcesses, 10, math.MaxInt64 - 1, ""},
		{"max limit zero used", proto.ProblemOpenFiles, 0, math.MaxInt64, ""},
		{"negative used", proto.ProblemOpenFiles, -5, 100, ""},
		{"2e17 open files below 90%", proto.ProblemOpenFiles, 179_999_999_999_999_999, limit2e17, ""},
		{"2e17 open files at 91% warning", proto.ProblemOpenFiles, 182_000_000_000_000_000, limit2e17, proto.ProblemWarning},
		{"2e17 open files below 98% warning", proto.ProblemOpenFiles, 195_999_999_999_999_999, limit2e17, proto.ProblemWarning},
		{"2e17 open files at 98% critical", proto.ProblemOpenFiles, 196_000_000_000_000_000, limit2e17, proto.ProblemCritical},
		{"max-1 open files just below 90%", proto.ProblemOpenFiles, limit90OfMax - 1, math.MaxInt64 - 1, ""},
		{"max-1 open files at 90% warning", proto.ProblemOpenFiles, limit90OfMax, math.MaxInt64 - 1, proto.ProblemWarning},
		{"max-1 open files just below 98%", proto.ProblemOpenFiles, limit98OfMax - 1, math.MaxInt64 - 1, proto.ProblemWarning},
		{"max-1 open files at 98% critical", proto.ProblemOpenFiles, limit98OfMax, math.MaxInt64 - 1, proto.ProblemCritical},
		{"max-1 procs just below 100% warning", proto.ProblemProcesses, math.MaxInt64 - 2, math.MaxInt64 - 1, proto.ProblemWarning},
		{"max-1 procs at 100% critical", proto.ProblemProcesses, math.MaxInt64 - 1, math.MaxInt64 - 1, proto.ProblemCritical},
	} {
		p, ok := countProblem(c.kind, limitReading{used: c.used, limit: c.limit})
		got := ""
		if ok {
			got = p.Severity
		}
		if got != c.want {
			t.Errorf("%s (%s %d/%d): got %q, want %q", c.name, c.kind, c.used, c.limit, got, c.want)
		}
	}
}

func TestTighterLargeLimitsNoOverflow(t *testing.T) {
	largeUser := limitReading{used: 500, limit: 1 << 55, culprit: "zombie", culpritCount: 60}
	tightCG := limitReading{used: 950, limit: 1000}
	got := tighter(largeUser, tightCG)
	if got.used != 950 || got.limit != 1000 || got.culprit != "zombie" || got.culpritCount != 60 {
		t.Fatalf("tighter(largeUser, tightCG) = %+v, want tightCG with preserved culprit", got)
	}
	got = tighter(tightCG, largeUser)
	if got.used != 950 || got.limit != 1000 || got.culprit != "zombie" || got.culpritCount != 60 {
		t.Fatalf("tighter(tightCG, largeUser) = %+v, want tightCG with preserved culprit", got)
	}

	nearMaxA := limitReading{used: math.MaxInt64 - 10, limit: math.MaxInt64}
	nearMaxB := limitReading{used: math.MaxInt64 - 1, limit: math.MaxInt64}
	if got := tighter(nearMaxA, nearMaxB); got != nearMaxB {
		t.Fatalf("tighter(nearMaxA, nearMaxB) = %+v, want %+v", got, nearMaxB)
	}

	halfBig := limitReading{used: 1 << 60, limit: 1 << 61}
	halfSmall := limitReading{used: 1, limit: 2}
	if got := tighter(halfBig, halfSmall); got != halfBig {
		t.Fatalf("equal ratios must keep a: got %+v, want %+v", got, halfBig)
	}
}

func TestRapidCountProblemAndTighterMatchExactRationals(t *testing.T) {
	drawVal := func(rt *rapid.T, label string) int64 {
		switch rapid.IntRange(0, 4).Draw(rt, label+"_bucket") {
		case 0:
			return rapid.Int64Range(-10, 1000).Draw(rt, label+"_small")
		case 1:
			return rapid.Int64Range(math.MaxInt64/50-100, math.MaxInt64/50+100).Draw(rt, label+"_div50")
		case 2:
			return rapid.Int64Range(math.MaxInt64/10-100, math.MaxInt64/9+100).Draw(rt, label+"_div10")
		case 3:
			return rapid.Int64Range(math.MaxInt64-1000, math.MaxInt64).Draw(rt, label+"_nearmax")
		default:
			return rapid.Int64Range(0, math.MaxInt64).Draw(rt, label+"_full")
		}
	}
	bigMul := func(a, b int64) *big.Int {
		return new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	}

	rapid.Check(t, func(rt *rapid.T) {
		used := drawVal(rt, "used")
		limit := drawVal(rt, "limit")
		kind := proto.ProblemProcesses
		if rapid.Bool().Draw(rt, "open_files") {
			kind = proto.ProblemOpenFiles
		}

		want := ""
		if limit > 0 && used > 0 && bigMul(used, 10).Cmp(bigMul(limit, 9)) >= 0 {
			want = proto.ProblemWarning
			if kind == proto.ProblemProcesses && used >= limit ||
				kind == proto.ProblemOpenFiles && bigMul(used, 50).Cmp(bigMul(limit, 49)) >= 0 {
				want = proto.ProblemCritical
			}
		}
		p, ok := countProblem(kind, limitReading{used: used, limit: limit})
		got := ""
		if ok {
			got = p.Severity
		}
		if got != want {
			rt.Fatalf("countProblem(%s, %d/%d) = %q, want %q", kind, used, limit, got, want)
		}

		a := limitReading{used: drawVal(rt, "a_used"), limit: drawVal(rt, "a_limit")}
		b := limitReading{used: drawVal(rt, "b_used"), limit: drawVal(rt, "b_limit")}
		gotTighter := tighter(a, b)
		wantTighter := a
		switch {
		case a.limit <= 0:
			wantTighter = b
		case b.limit > 0:
			au, bu := max(a.used, 0), max(b.used, 0)
			if bigMul(bu, a.limit).Cmp(bigMul(au, b.limit)) > 0 {
				wantTighter = b
			}
		}
		if gotTighter != wantTighter {
			rt.Fatalf("tighter(%+v, %+v) = %+v, want %+v", a, b, gotTighter, wantTighter)
		}
	})
}
