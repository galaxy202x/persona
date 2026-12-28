package deliveryverify_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type gateFleet map[string]proto.NodeInstanceID

func (f gateFleet) MachineResources(id string) (*proto.Machine, *proto.MetricSample, *bool) {
	m := &proto.Machine{ID: id, Online: true}
	if instance := f[id]; instance != "" {
		m.NodeInstance = &proto.NodeInstance{ID: instance, PID: 1, StartedAt: time.Unix(1, 0)}
	}
	return m, nil, nil
}

func missingGate() error {
	return &rpc.Error{Code: repositorywire.DeliveryGateNotConfigured, Message: "no delivery gate verifier is configured for this repository"}
}

func callGate(ctx context.Context, call deliveryverify.NodeCall, machine, repoURL, sha string) error {
	p := repositorywire.DeliveryEvidenceParams{
		Repository: "example/project", RepositoryURL: repoURL, Commit: repositorywire.CommitOID(sha),
	}
	return call(ctx, machine, repositorywire.MethodDeliveryGateStatus, p, new(repositorywire.DeliveryGateStatusResult))
}

func TestGateCacheRechecksOnDemandAndWhenConfigurationChanges(t *testing.T) {
	var cache deliveryverify.GateCache
	fleet := gateFleet{"machine-a": "initial"}
	now, _ := time.Parse(time.RFC3339, checkedAt)
	var calls []repositorywire.CommitOID
	call := func(_ context.Context, _, method string, params, out any) error {
		if method != repositorywire.MethodDeliveryGateStatus {
			t.Fatalf("unexpected RPC %s", method)
		}
		p := params.(repositorywire.DeliveryEvidenceParams)
		calls = append(calls, p.Commit)
		if fleet["machine-a"] == "initial" {
			return missingGate()
		}
		out.(*repositorywire.DeliveryGateStatusResult).State = repositorywire.DeliveryGatePassed
		return nil
	}
	check := func(sha string, fresh bool, at time.Time) assistantwire.DeliveryVerification {
		t.Helper()
		host := hostFor(repository.ReviewStatus{State: repository.ReviewOpen, HeadSHA: sha}, nil)
		return deliveryverify.Check(t.Context(), cache.Caller(call, fleet, fresh, at), host, prURL, nil, "", agent(), at)
	}
	first := check(headSHA, false, now)
	if gate := checkOf(t, first, assistantwire.DeliveryCheckGate); gate.Reason != "verifier_not_configured" || gate.Status != assistantwire.DeliveryUnverified {
		t.Fatalf("unconfigured gate = %+v", gate)
	}
	for lang, phrase := range map[string]string{
		"en": "No delivery verifier is set up", "zh-Hans": "尚未配置交付验证器", "ja": "検証ツールが設定されていません",
	} {
		if rendered := deliveryverify.RenderSummary(&first, lang); !strings.Contains(rendered, phrase) {
			t.Errorf("%s evidence omitted missing verifier: %s", lang, rendered)
		}
	}
	later := now.Add(time.Hour)
	second := check(otherSHA, false, later)
	if !deliveryverify.HasMissingGate(&second) || len(calls) != 1 {
		t.Fatalf("background checks = %v, report = %+v", calls, second)
	}
	if deliveryverify.HasPRReadFailure(&second) || cache.RecheckDue(&first, fleet, agent, later) {
		t.Fatalf("unchanged configuration or a missing verifier alone scheduled a recheck: %+v", second)
	}
	check(otherSHA, true, later)
	if want := []repositorywire.CommitOID{headSHA, otherSHA}; !slices.Equal(calls, want) {
		t.Fatalf("explicit check calls = %v, want %v", calls, want)
	}

	fleet["machine-a"] = "after-config-change"
	if !cache.RecheckDue(&first, fleet, agent, later) {
		t.Fatal("saved missing-verifier report was reused after configuration changed")
	}
	for _, sha := range []string{headSHA, otherSHA} {
		report := check(sha, false, later)
		if gate := checkOf(t, report, assistantwire.DeliveryCheckGate); gate.Reason != "gate_passed" || gate.Commit != sha {
			t.Fatalf("configured gate for %s = %+v", sha, gate)
		}
	}
	if want := []repositorywire.CommitOID{headSHA, otherSHA, headSHA, otherSHA}; !slices.Equal(calls, want) {
		t.Fatalf("recovered checks = %v, want %v", calls, want)
	}
}

func TestGateCacheBoundsQuietPeriodWithoutNodeInstance(t *testing.T) {
	var cache deliveryverify.GateCache
	now, _ := time.Parse(time.RFC3339, checkedAt)
	report := &assistantwire.DeliveryVerification{Checks: []assistantwire.DeliveryCheck{
		{Kind: assistantwire.DeliveryCheckPR, URL: prURL},
		{Kind: assistantwire.DeliveryCheckGate, Status: assistantwire.DeliveryUnverified, Reason: "host_not_connected"},
	}}
	var calls int
	call := func(_ context.Context, _, _ string, _, out any) error {
		calls++
		if calls == 1 {
			return missingGate()
		}
		out.(*repositorywire.DeliveryGateStatusResult).State = repositorywire.DeliveryGatePassed
		return nil
	}
	check := func(at time.Time, wantMissing bool) {
		t.Helper()
		err := callGate(t.Context(), cache.Caller(call, nil, false, at), "machine-a", "https://github.com/example/project", headSHA)
		if (err != nil) != wantMissing {
			t.Fatalf("gate at %v = %v, want missing %v", at, err, wantMissing)
		}
	}
	check(now, true)
	quiet := now.Add(9 * time.Minute)
	check(quiet, true)
	expired := now.Add(10 * time.Minute)
	if calls != 1 || cache.RecheckDue(report, nil, agent, quiet) || !cache.RecheckDue(report, nil, agent, expired) {
		t.Fatalf("legacy quiet boundary: calls=%d", calls)
	}
	check(expired, false)
	if calls != 2 {
		t.Fatalf("gate calls = %d, want 2", calls)
	}
}

func TestGateCacheKeepsTransientErrorsRetryable(t *testing.T) {
	for name, outage := range map[string]error{
		"timeout": context.DeadlineExceeded,
		"offline": rpc.ErrClosed,
		"auth":    &rpc.Error{Code: "authentication_failed", Message: "authentication is not configured"},
		"text":    errors.New("not_configured"),
	} {
		t.Run(name, func(t *testing.T) {
			var cache deliveryverify.GateCache
			fleet := gateFleet{"machine-a": "initial"}
			var calls int
			call := func(_ context.Context, _, _ string, _, out any) error {
				calls++
				if calls == 1 {
					return outage
				}
				out.(*repositorywire.DeliveryGateStatusResult).State = repositorywire.DeliveryGatePassed
				return nil
			}
			gate := cache.Caller(call, fleet, false, time.Now())
			const repo = "https://github.com/example/project"
			if err := callGate(t.Context(), gate, "machine-a", repo, headSHA); !errors.Is(err, outage) {
				t.Fatalf("first check = %v, want %v", err, outage)
			}
			if err := callGate(t.Context(), gate, "machine-a", repo, headSHA); err != nil || calls != 2 {
				t.Fatalf("recovery = %v, calls=%d", err, calls)
			}
		})
	}
}

func TestGateCacheStillTriesASecondNodeWithAnUnavailableVerifier(t *testing.T) {
	var cache deliveryverify.GateCache
	fleet := gateFleet{"machine-a": "initial", "machine-b": "initial"}
	agents := append(agent(), proto.Session{MachineID: "machine-b"})
	var calls []string
	call := func(_ context.Context, machine, _ string, _, out any) error {
		calls = append(calls, machine)
		if machine == "machine-b" {
			return missingGate()
		}
		if len(calls) == 1 {
			return context.DeadlineExceeded
		}
		out.(*repositorywire.DeliveryGateStatusResult).State = repositorywire.DeliveryGatePassed
		return nil
	}
	now := time.Now()
	gate := cache.Caller(call, fleet, false, now)
	host := hostFor(repository.ReviewStatus{State: repository.ReviewOpen, HeadSHA: headSHA}, nil)
	first := deliveryverify.Check(t.Context(), gate, host, prURL, nil, "", agents, now)
	if check := checkOf(t, first, assistantwire.DeliveryCheckGate); check.Reason != "node_timeout" || deliveryverify.HasMissingGate(&first) {
		t.Fatalf("mixed node results hid the retryable error: %+v", check)
	}
	second := deliveryverify.Check(t.Context(), gate, host, prURL, nil, "", agents, now)
	if check := checkOf(t, second, assistantwire.DeliveryCheckGate); check.Reason != "gate_passed" {
		t.Fatalf("the verifier did not recover: %+v", check)
	}
	if want := []string{"machine-a", "machine-b", "machine-a"}; !slices.Equal(calls, want) {
		t.Fatalf("node calls = %v, want %v", calls, want)
	}
}

func TestGateCacheSharesConcurrentMissingProbeAcrossCommits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache deliveryverify.GateCache
		probed, release := make(chan struct{}), make(chan struct{})
		calls := 0
		call := func(context.Context, string, string, any, any) error {
			calls++
			if calls == 1 {
				close(probed)
				<-release
			}
			return missingGate()
		}
		gate := cache.Caller(call, gateFleet{"machine-a": "initial"}, false, time.Now())
		const repo = "https://github.com/example/project"
		results := make(chan error, 2)
		go func() { results <- callGate(t.Context(), gate, "machine-a", repo, headSHA) }()
		<-probed
		go func() { results <- callGate(t.Context(), gate, "machine-a", repo, otherSHA) }()
		ctx, cancel := context.WithCancel(t.Context())
		cancelled := make(chan error, 1)
		go func() { cancelled <- callGate(ctx, gate, "machine-a", repo, otherSHA) }()
		synctest.Wait()
		cancel()
		if err := <-cancelled; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled waiter = %v", err)
		}
		close(release)
		for range 2 {
			if err := <-results; err == nil || err.Error() != missingGate().Error() {
				t.Fatalf("missing-verifier result = %v", err)
			}
		}
		if calls != 1 {
			t.Fatalf("simultaneous background requests reached the node %d times", calls)
		}
	})
}

func TestGateCacheKeepsMachineRepositoryAndGenerationIsolation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var cache deliveryverify.GateCache
		fleet := gateFleet{}
		type scope struct{ machine, repo, generation int }
		seen := make(map[scope]bool)
		for i := range 30 {
			s := scope{
				machine:    rapid.IntRange(1, 2).Draw(rt, fmt.Sprintf("machine-%d", i)),
				repo:       rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("repo-%d", i)),
				generation: rapid.IntRange(1, 2).Draw(rt, fmt.Sprintf("generation-%d", i)),
			}
			fresh := rapid.Bool().Draw(rt, fmt.Sprintf("explicit-%d", i))
			machine := fmt.Sprintf("machine-%d", s.machine)
			fleet[machine] = proto.NodeInstanceID(fmt.Sprintf("node-%d", s.generation))
			repo := fmt.Sprintf("https://forge-%d.example.org/example/project", s.repo)
			if rapid.Bool().Draw(rt, fmt.Sprintf("alternate-url-%d", i)) {
				repo = fmt.Sprintf("https://FORGE-%d.example.org:443/example/Project.git/", s.repo)
			}
			var called bool
			call := func(context.Context, string, string, any, any) error {
				called = true
				return missingGate()
			}
			gate := cache.Caller(call, fleet, fresh, time.Now())
			if err := callGate(t.Context(), gate, machine, repo, headSHA); err == nil || called != (fresh || !seen[s]) {
				rt.Fatalf("scope %+v explicit=%v seen=%v: called=%v err=%v", s, fresh, seen[s], called, err)
			}
			seen[s] = true
		}
	})
}
