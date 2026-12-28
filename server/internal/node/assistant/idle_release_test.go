package assistant

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
)

func TestIdleCompactionDeliveryWaitFitsRelayBudget(t *testing.T) {
	if compactbeforeinput.DeliveryWait <= 0 || compactbeforeinput.DeliveryWait >= 90*time.Second {
		t.Fatalf("idle delivery wait %s does not fit the manager's 90s relay budget", compactbeforeinput.DeliveryWait)
	}
	if compactbeforeinput.DeliveryWait >= CompactTimeout {
		t.Fatal("delivery still waits for the entire compaction timeout")
	}
}

// A policy without release fields is what an older manager sends, and what a newer one sends while neither setting
// is saved: on the wire it stays the shape #8700 defined, so older nodes and stored records see nothing new.
func TestIdleReleasePolicyWireShape(t *testing.T) {
	idleCompactPolicy := assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 300000}
	raw, _ := json.Marshal(idleCompactPolicy)
	if string(raw) != `{"enabled":true,"idle_minutes":30,"context_tokens":300000}` {
		t.Fatalf("policy without release fields: %s", raw)
	}
	withRelease := idleCompactPolicy
	withRelease.ReleaseMinutes, withRelease.ReleaseTokens = 45, 200000
	raw, _ = json.Marshal(withRelease)
	var old struct { // the type an older node decodes into
		Enabled       bool `json:"enabled"`
		IdleMinutes   int  `json:"idle_minutes"`
		ContextTokens int  `json:"context_tokens"`
	}
	if err := json.Unmarshal(raw, &old); err != nil || !old.Enabled || old.IdleMinutes != 30 || old.ContextTokens != 300000 {
		t.Fatalf("an older node reads %s as %+v (%v)", raw, old, err)
	}
}

func TestIdleReleaseOfKeepsOnlyValuesInRange(t *testing.T) {
	for _, c := range []struct {
		minutes, tokens int
		want            ReleaseWindow
	}{
		{0, 0, ReleaseWindow{}},
		{4, 9999, ReleaseWindow{}},
		{56, 10000001, ReleaseWindow{}},
		{-1, -1, ReleaseWindow{}},
		{5, 10000, NewReleaseWindow(5*time.Minute, 10000)},
		{55, 10000000, NewReleaseWindow(55*time.Minute, 10000000)},
		{45, 0, NewReleaseWindow(45*time.Minute, 0)},
		{0, 200000, NewReleaseWindow(0, 200000)},
	} {
		got := ReleaseOf(assistantwire.IdleCompaction{ReleaseMinutes: c.minutes, ReleaseTokens: c.tokens})
		if got != c.want {
			t.Fatalf("ReleaseOf(%d, %d) = %+v, want %+v", c.minutes, c.tokens, got, c.want)
		}
	}
}

type idleReleaseProc struct {
	Proc

	agent         string
	lastActive    time.Time
	compactIdleAt int
	contextTokens int
	release       ReleaseWindow
	round         bool
	compacted     bool
	compacting    bool
	tasks         []string
}

func (p *idleReleaseProc) W122Agent() string               { return p.agent }
func (p *idleReleaseProc) W122Attributable() bool          { return true }
func (p *idleReleaseProc) W122Busy() bool                  { return false }
func (p *idleReleaseProc) W122Manual() bool                { return false }
func (p *idleReleaseProc) W122ControlsLen() int            { return 0 }
func (p *idleReleaseProc) W122Written() []WrittenInput     { return nil }
func (p *idleReleaseProc) W122Lifecycle() bool             { return false }
func (p *idleReleaseProc) W122HasCodex() bool              { return false }
func (p *idleReleaseProc) W122TasksLen() int               { return len(p.tasks) }
func (p *idleReleaseProc) W122LastActive() time.Time       { return p.lastActive }
func (p *idleReleaseProc) W122ReleaseAfter() time.Duration { return p.release.After() }
func (p *idleReleaseProc) W122CompactIdleAt() int          { return p.compactIdleAt }
func (p *idleReleaseProc) W122ReleaseCompactAt() int       { return p.release.CompactAt() }
func (p *idleReleaseProc) W122Round() bool                 { return p.round }
func (p *idleReleaseProc) W122Compacted() bool             { return p.compacted }
func (p *idleReleaseProc) W122ContextTokens() int          { return p.contextTokens }

// ReapableWith and IdleCompactable on their own: no release policy keeps 20 minutes and the window's threshold; a
// policy moves the time and replaces the threshold, above or below the window's.
func TestIdleReleaseTimeAndThreshold(t *testing.T) {
	reapable := func(p *idleReleaseProc, at time.Time) bool {
		return ReapableWith(p, at, false, IdleTimeout, TaskMaxIdle, InputKeep)
	}
	compactable := func(p *idleReleaseProc) bool {
		return IdleCompactable(p, IdleCompactDefault)
	}

	now := time.Now()
	p := &idleReleaseProc{agent: "claude", lastActive: now, compactIdleAt: 750000, contextTokens: 250000}
	if reapable(p, now.Add(IdleTimeout-time.Minute)) || !reapable(p, now.Add(IdleTimeout+time.Minute)) {
		t.Fatal("without a release policy an idle process must still go after 20 minutes")
	}
	if compactable(p) {
		t.Fatal("without a release policy the threshold must stay the window's (750000)")
	}
	p.release = NewReleaseWindow(45*time.Minute, 200000)
	if reapable(p, now.Add(44*time.Minute)) || !reapable(p, now.Add(46*time.Minute)) {
		t.Fatal("a 45-minute release policy was not followed")
	}
	if !compactable(p) {
		t.Fatal("a 200000-token release threshold must compact a 250000-token context under a 1M window")
	}
	p.contextTokens = 199999
	if compactable(p) {
		t.Fatal("a context below the release threshold was compacted")
	}
	// Above the window's threshold: the absolute number stands, the window does not pull it down.
	p.compactIdleAt, p.contextTokens, p.release = 300000, 400000, NewReleaseWindow(45*time.Minute, 800000)
	if compactable(p) {
		t.Fatal("an 800000-token release threshold compacted a 400000-token context")
	}
	// What never compacts still doesn't: a supervision round, a process compacted once, one compacting now.
	p.release = NewReleaseWindow(45*time.Minute, 200000)
	for _, c := range []func(*idleReleaseProc){
		func(p *idleReleaseProc) { p.round = true },
		func(p *idleReleaseProc) { p.compacted = true },
		func(p *idleReleaseProc) { p.compacting = true },
		func(p *idleReleaseProc) { p.agent = "codex" },
	} {
		q := &idleReleaseProc{agent: "claude", contextTokens: 400000, release: p.release}
		c(q)
		if compactable(q) {
			t.Fatalf("release threshold compacted an excluded process: %+v", q)
		}
	}
	// Background tasks still keep a process past the release time.
	q := &idleReleaseProc{agent: "claude", lastActive: now, tasks: []string{"tail -f"}, release: NewReleaseWindow(5*time.Minute, 0)}
	if reapable(q, now.Add(time.Hour)) {
		t.Fatal("a release policy let a process with background tasks go")
	}
}

type interactiveCompactProc struct{ *idleReleaseProc }

func (p *interactiveCompactProc) W122Compacting() (bool, bool) { return p.compacting, true }

func TestInteractiveCompactionReapWindow(t *testing.T) {
	now := time.Now()
	p := &idleReleaseProc{lastActive: now, compacting: true}
	reap := func(proc Proc, elapsed time.Duration) bool {
		return ReapableWith(proc, now.Add(elapsed), false, IdleTimeout, TaskMaxIdle, InputKeep)
	}
	interactive := &interactiveCompactProc{p}
	if reap(interactive, 13*time.Minute) || !reap(interactive, 17*time.Minute) || !reap(p, 11*time.Minute) {
		t.Fatal("the interactive bridge needs its full wait with a bounded fallback only for that bridge")
	}
}

func (p *idleReleaseProc) W122Compacting() (bool, bool) { return p.compacting, false }
