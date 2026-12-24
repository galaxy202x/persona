package pressure

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// stubHub answers the typed host.pressure call with a settable JSON body or error and counts the calls.
type stubHub struct {
	mu    sync.Mutex
	body  string
	err   error
	calls atomic.Int64
	gate  chan struct{} // when set, a call waits for it
}

func (h *stubHub) set(body string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.body, h.err = body, err
}

// hostPressure is ext.Hub.HostPressure's shape: a Pressure or an error.
func (h *stubHub) hostPressure(ctx context.Context) (ext.Pressure, error) {
	h.calls.Add(1)
	if h.gate != nil {
		select {
		case <-h.gate:
		case <-ctx.Done():
			return ext.Pressure{Tier: ext.PressureL0}, ctx.Err()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return ext.Pressure{Tier: ext.PressureL0}, h.err
	}
	var p ext.Pressure
	if err := json.Unmarshal([]byte(h.body), &p); err != nil {
		return ext.Pressure{Tier: ext.PressureL0}, err
	}
	return p, nil
}

type fakeClock struct {
	mu  sync.Mutex
	cur time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur = c.cur.Add(d)
}

type logBook struct {
	mu    sync.Mutex
	lines []string
}

func (l *logBook) logf(format string, _ ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, format)
}

func (l *logBook) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			n++
		}
	}
	return n
}

func newTestClient(h *stubHub) (*Client, *fakeClock, *logBook) {
	clock := &fakeClock{cur: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	logs := &logBook{}
	c := NewClient(h.hostPressure, logs.logf)
	c.Now = clock.now
	return c, clock, logs
}

const contractBody = `{
  "tier": "L2",
  "reasons": ["fg_active", "db_fg_pool", "mem_soft_limit", "io_psi", "load_avg"],
  "foreground_active": 3,
  "db_fg_waiting": 1,
  "db_fg_utilization": 0.75,
  "manager_mem_bytes": 1048576,
  "manager_mem_soft_limit_bytes": 2097152,
  "manager_mem_ratio": 0.5,
  "io_some_avg10": 1.5,
  "io_full_avg10": 0.5,
  "cpu_some_avg10": 2.5,
  "load_per_cpu": 0.9,
  "retry_after_ms": 4000
}`

func TestClientReadsTheContract(t *testing.T) {
	// The typed SDK Pressure decodes the whole wire contract; the Client turns it into a Reading.
	var p ext.Pressure
	dec := json.NewDecoder(strings.NewReader(contractBody))
	dec.DisallowUnknownFields() // every field of the contract has a home
	if err := dec.Decode(&p); err != nil {
		t.Fatal(err)
	}
	if p.Tier != ext.PressureL2 || p.DBFgUtilization != 0.75 || p.ManagerMemSoftLimitBytes != 2097152 ||
		p.LoadPerCPU != 0.9 || p.RetryAfterMS != 4000 {
		t.Fatalf("pressure = %+v", p)
	}
	h := &stubHub{body: contractBody}
	c, _, _ := newTestClient(h)
	r := c.Read(context.Background())
	want := []string{"fg_active", "db_fg_pool", "mem_soft_limit", "io_psi", "load_avg"}
	if r.Tier != L2 || r.RetryAfter != 4*time.Second || !slices.Equal(r.Reasons, want) {
		t.Fatalf("reading = %+v", r)
	}
}

// The typed Hub.HostPressure already fails open: an older hub (reason "unsupported", no error) and a tier this SDK
// does not know (reason "unknown_tier", read as L0) log once and cool down for the first, and read as L0 for both.
func TestClientReadsTypedFailOpenReasons(t *testing.T) {
	h := &stubHub{body: `{"tier":"L0","reasons":["unsupported"],"retry_after_ms":0}`}
	c, clock, logs := newTestClient(h)
	for range 10 {
		if r := c.Read(context.Background()); r.Tier != L0 || len(r.Reasons) != 0 {
			t.Fatalf("unsupported read as %+v", r)
		}
		clock.add(2 * DefaultTTL)
	}
	if n := h.calls.Load(); n != 1 {
		t.Fatalf("calls during the cooldown = %d", n)
	}
	if n := logs.count("unavailable"); n != 1 {
		t.Fatalf("log lines = %d", n)
	}
	// The hub was upgraded: after the cooldown the method answers.
	h.set(`{"tier":"L1","reasons":["io_psi"],"retry_after_ms":2000}`, nil)
	clock.add(DefaultCooldown)
	if r := c.Read(context.Background()); r.Tier != L1 || r.RetryAfter != 2*time.Second || !slices.Equal(r.Reasons, []string{"io_psi"}) {
		t.Fatalf("after the cooldown reading = %+v", r)
	}
	// An unknown tier from a newer hub, already normalized to L0 by the typed call, adds no host reason.
	h.set(`{"tier":"L0","reasons":["mem_soft_limit","unknown_tier"],"retry_after_ms":0}`, nil)
	clock.add(DefaultTTL)
	if r := c.Read(context.Background()); r.Tier != L0 || r.RetryAfter != 0 || !slices.Equal(r.Reasons, []string{"mem_soft_limit"}) {
		t.Fatalf("unknown tier read as %+v", r)
	}
}

func TestClientCachesForTheTTL(t *testing.T) {
	h := &stubHub{body: `{"tier":"L1"}`}
	c, clock, _ := newTestClient(h)
	for range 5 {
		if r := c.Read(context.Background()); r.Tier != L1 {
			t.Fatalf("tier = %v", r.Tier)
		}
	}
	if n := h.calls.Load(); n != 1 {
		t.Fatalf("calls inside the TTL = %d", n)
	}
	h.set(`{"tier":"L0"}`, nil)
	clock.add(DefaultTTL)
	if r := c.Read(context.Background()); r.Tier != L0 || h.calls.Load() != 2 {
		t.Fatalf("after the TTL: tier=%v calls=%d", r.Tier, h.calls.Load())
	}
}

func TestClientSharesOneCall(t *testing.T) {
	h := &stubHub{body: `{"tier":"L2"}`, gate: make(chan struct{})}
	c, _, _ := newTestClient(h)
	c.Timeout = time.Minute
	const readers = 32
	var wg sync.WaitGroup
	got := make(chan Tier, readers)
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got <- c.Read(context.Background()).Tier
		}()
	}
	for h.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	close(h.gate)
	wg.Wait()
	close(got)
	for tier := range got {
		if tier != L2 {
			t.Fatalf("a reader got %v", tier)
		}
	}
	if n := h.calls.Load(); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}
}

func TestClientOldHubReadsAsL0AndCoolsDown(t *testing.T) {
	for name, err := range map[string]error{
		"coded":         &ext.Error{Code: "unknown_method", Message: "unknown method host.pressure"},
		"message only":  errors.New("method not found"),
		"unimplemented": &ext.Error{Code: "unimplemented", Message: "no"},
		// A hub that does not grant the method to extensions is not asked every look either.
		"permission_denied":         &ext.Error{Code: "permission_denied", Message: "not granted"},
		"permission_denied as text": errors.New("rpc error: permission_denied"),
		"permission denied as text": errors.New("Permission denied for host.pressure"),
	} {
		t.Run(name, func(t *testing.T) {
			h := &stubHub{err: err}
			c, clock, logs := newTestClient(h)
			for range 20 {
				if r := c.Read(context.Background()); r.Tier != L0 {
					t.Fatalf("tier = %v", r.Tier)
				}
				clock.add(2 * DefaultTTL)
			}
			if n := h.calls.Load(); n != 1 {
				t.Fatalf("calls during the cooldown = %d", n)
			}
			if n := logs.count("unavailable"); n != 1 {
				t.Fatalf("log lines = %d", n)
			}
			// The hub was upgraded: after the cooldown the method is asked again and answers.
			h.set(`{"tier":"L1"}`, nil)
			clock.add(DefaultCooldown)
			if r := c.Read(context.Background()); r.Tier != L1 {
				t.Fatalf("after the cooldown tier = %v", r.Tier)
			}
		})
	}
}

func TestClientTransientErrorsAndUnknownTiersFailOpen(t *testing.T) {
	h := &stubHub{err: errors.New("hub busy")}
	c, clock, logs := newTestClient(h)
	for i := range 4 {
		if r := c.Read(context.Background()); r.Tier != L0 {
			t.Fatalf("tier = %v", r.Tier)
		}
		if n := h.calls.Load(); n != int64(i+1) {
			t.Fatalf("a transient error is asked again after the TTL: calls = %d", n)
		}
		clock.add(DefaultTTL)
	}
	if n := logs.count("unavailable"); n != 1 {
		t.Fatalf("repeated failures logged %d times", n)
	}
	for _, body := range []string{`{"tier":"L9","retry_after_ms":9000}`, `{}`, `{"tier":"l2"}`, `{"tier":2}`} {
		h.set(body, nil)
		clock.add(DefaultTTL)
		if r := c.Read(context.Background()); r.Tier != L0 || r.RetryAfter != 0 {
			t.Fatalf("%s read as %+v", body, r)
		}
	}
}

func TestClientSlowCallTimesOutAsL0(t *testing.T) {
	h := &stubHub{body: `{"tier":"L2"}`, gate: make(chan struct{})}
	c, _, _ := newTestClient(h)
	c.Timeout = 10 * time.Millisecond
	if r := c.Read(context.Background()); r.Tier != L0 {
		t.Fatalf("tier = %v", r.Tier)
	}
}

func TestClientCanceledReaderLeavesAtOnce(t *testing.T) {
	h := &stubHub{body: `{"tier":"L2"}`, gate: make(chan struct{})}
	c, _, _ := newTestClient(h)
	c.Timeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Reading, 1)
	go func() { done <- c.Read(ctx) }()
	for h.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case r := <-done:
		if r.Tier != L0 {
			t.Fatalf("tier = %v", r.Tier)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a canceled reader waited for the call")
	}
	// The call itself goes on for the others and is not spoiled by the one who left.
	other := make(chan Reading, 1)
	go func() { other <- c.Read(context.Background()) }()
	close(h.gate)
	if r := <-other; r.Tier != L2 {
		t.Fatalf("the next reader got %v", r.Tier)
	}
}

func TestClientSurvivesATransportPanic(t *testing.T) {
	c := NewClient(func(context.Context) (ext.Pressure, error) { panic("no peer") }, nil)
	if r := c.Read(context.Background()); r.Tier != L0 {
		t.Fatalf("tier = %v", r.Tier)
	}
	var none *Client
	if r := none.Read(context.Background()); r.Tier != L0 {
		t.Fatalf("nil client tier = %v", r.Tier)
	}
}
