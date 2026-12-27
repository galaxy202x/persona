package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

const mainConv = "conv-main"

// failureStore is what these tests read of a manager's store: memRelayStore, or Postgres.
type failureStore interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
	SettingsPrefix(context.Context, string) (map[string]json.RawMessage, error)
}

// layouts runs test for each stored shape of the relay: one document, and a row per conversation.
func layouts(t *testing.T, test func(t *testing.T)) {
	for name, rowWrites := range map[string]string{"document": "", "rows": "1"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(cutover, rowWrites)
			test(t)
		})
	}
}

// useMain makes mainConv on server the main conversation of the managers on st.
func useMain(t *testing.T, st failureStore) {
	t.Helper()
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{"main": mainConv, "main_machine_id": "server"}); err != nil {
		t.Fatal(err)
	}
}

// memManager is a manager process on st, which another one may have used before it or use beside it.
func memManager(t *testing.T, st *memRelayStore) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{Hub: hub{}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	t.Cleanup(s.Close)
	return s
}

func newMain(t *testing.T) (*memRelayStore, *assistant.Service) {
	t.Helper()
	st := newMemRelayStore()
	useMain(t, st)
	return st, memManager(t, st)
}

// report sends the failure fingerprint of a whole batch, or of the task todo, as machine's node does.
func report(s *assistant.Service, machine, todo, fingerprint string) (string, error) {
	f := assistantwire.DeploymentFailure{TodoID: wireids.TodoID(todo), Batch: "batch", Stage: "verify", Log: "/tmp/deploy.log",
		Fingerprint: fingerprint, Summary: "failure " + fingerprint + "."}
	if todo == "" {
		f.Target = assistantwire.DeploymentFailureTargetMain
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	reply, _, err := s.NodeAnswer(context.Background(), machine, assistantwire.MethodDeploymentFailure, raw)
	status, _ := reply.(map[string]string)
	return status["status"], err
}

func wantReport(t *testing.T, s *assistant.Service, fingerprint, want string) {
	t.Helper()
	if status, err := report(s, "server", "", fingerprint); err != nil || status != want {
		t.Fatalf("report %s = %q, %v; want %q", fingerprint, status, err, want)
	}
}

type wake struct {
	message
	From string `json:"from"`
}

// wantStored checks that st holds kept fingerprints, and one wake each, in order, for queued ("" for any
// failure). It returns the wakes.
func wantStored(t *testing.T, st failureStore, kept int, queued ...string) []wake {
	t.Helper()
	var doc struct {
		DeploymentFailures map[string]time.Time `json:"deployment_failures"`
		Queue              map[string][]wake    `json:"queue"`
	}
	var r struct {
		Queue []wake `json:"queue"`
	}
	if _, err := st.Setting(t.Context(), relayKey, &doc); err != nil {
		t.Fatal(err)
	}
	stored, err := st.SettingsPrefix(t.Context(), rowPrefix+mainConv)
	if err != nil {
		t.Fatal(err)
	}
	if raw, ok := stored[rowPrefix+mainConv]; ok {
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
	}
	q, other := doc.Queue[mainConv], r.Queue
	if os.Getenv(cutover) == "1" {
		q, other = other, q
	}
	if len(doc.DeploymentFailures) != kept || len(q) != len(queued) || len(other) != 0 {
		t.Fatalf("stored %d fingerprints and %d wakes (%d in the other layout), want %d and %d",
			len(doc.DeploymentFailures), len(q), len(other), kept, len(queued))
	}
	ids := map[string]bool{}
	for i, fingerprint := range queued {
		if ids[q[i].OnceID] = true; fingerprint != "" && !strings.Contains(q[i].Text, "failure "+fingerprint+".") {
			t.Errorf("wake %d does not report %s: %s", i, fingerprint, q[i].Text)
		}
	}
	if len(ids) != len(queued) {
		t.Errorf("%d delivery IDs for %d wakes", len(ids), len(queued))
	}
	return q
}

// passTime moves the stored fingerprints d into the past. A manager started afterwards sees them that old.
func passTime(t *testing.T, st failureStore, d time.Duration) {
	t.Helper()
	var doc map[string]json.RawMessage
	var seen map[string]time.Time
	if _, err := st.Setting(t.Context(), relayKey, &doc); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(doc["deployment_failures"], &seen); err != nil {
		t.Fatal(err)
	}
	for key, at := range seen {
		seen[key] = at.Add(-d)
	}
	raw, err := json.Marshal(seen)
	if err != nil {
		t.Fatal(err)
	}
	doc["deployment_failures"] = raw
	if err := st.PutSetting(t.Context(), relayKey, doc); err != nil {
		t.Fatal(err)
	}
}

func TestDeploymentFailureExpiresAcrossRestarts(t *testing.T) {
	layouts(t, func(t *testing.T) {
		st, s := newMain(t)
		wantReport(t, s, "a", "queued")
		s.Close()
		passTime(t, st, 23*time.Hour)
		s = memManager(t, st)
		wantReport(t, s, "a", "duplicate")
		wantReport(t, s, "b", "queued")
		wantStored(t, st, 2, "a", "b")
		s.Close()
		passTime(t, st, time.Hour)
		s = memManager(t, st)
		wantReport(t, s, "c", "queued") // a has expired and goes with this write
		wantStored(t, st, 2, "a", "b", "c")
		wantReport(t, s, "a", "queued")
		wantStored(t, st, 3, "a", "b", "c", "a")
	})
}

func TestConcurrentDeploymentFailuresQueueOnce(t *testing.T) {
	layouts(t, func(t *testing.T) {
		st, s := newMain(t)
		var reports sync.WaitGroup
		statuses := make([]string, 12)
		for i := range statuses {
			reports.Go(func() {
				fingerprint := strconv.Itoa(i % 3)
				status, err := report(s, "server", "", fingerprint)
				if err != nil {
					t.Error(err)
				}
				statuses[i] = fingerprint + " " + status
			})
		}
		reports.Wait()
		count := map[string]int{}
		for _, status := range statuses {
			count[status]++
		}
		want := map[string]int{"0 queued": 1, "1 queued": 1, "2 queued": 1, "0 duplicate": 3, "1 duplicate": 3, "2 duplicate": 3}
		if !maps.Equal(count, want) {
			t.Fatalf("statuses = %v, want %v", count, want)
		}
		var texts strings.Builder
		for _, w := range wantStored(t, st, 3, "", "", "") { // in the order they were admitted
			texts.WriteString(w.Text)
		}
		for i := range 3 {
			if n := strings.Count(texts.String(), "failure "+strconv.Itoa(i)+"."); n != 1 {
				t.Errorf("failure %d is in %d wakes", i, n)
			}
		}
	})
}

func TestDeploymentFailureSaveFailureRestoresAdmission(t *testing.T) {
	layouts(t, func(t *testing.T) {
		st, s := newMain(t)
		wantReport(t, s, "expired", "queued")
		s.Close()
		passTime(t, st, 2*time.Hour)
		s = memManager(t, st)
		wantReport(t, s, "live", "queued")
		s.Close()
		passTime(t, st, 22*time.Hour)
		s = memManager(t, st)
		send(t, s, "conv-other", "loaded")

		unavailable := errors.New("unavailable")
		fail := func(on bool) {
			st.mu.Lock()
			defer st.mu.Unlock()
			st.onCompareSingle, st.onCompareMulti = nil, nil
			if on {
				st.onCompareSingle = func(string, int64, any) (bool, int64, bool, error) { return true, 0, false, unavailable }
				st.onCompareMulti = func(map[string]int64, map[string]any) (bool, map[string]int64, bool, error) {
					return true, nil, false, unavailable
				}
			}
		}
		fail(true)
		if status, err := report(s, "server", "", "c"); !errors.Is(err, unavailable) || status != "" {
			t.Fatalf("report with a failing store = %q, %v", status, err)
		}
		fail(false)
		wantStored(t, st, 2, "expired", "live")
		// The next save writes the manager's own state: nothing of the refused report may be in it.
		spoke(s, "conv-other")
		wantStored(t, st, 2, "expired", "live")
		wantReport(t, s, "c", "queued")
		wantStored(t, st, 2, "expired", "live", "c")
		wantReport(t, s, "live", "duplicate")
	})
}

func TestDeploymentFailureMergesAnotherWritersAdmission(t *testing.T) {
	layouts(t, func(t *testing.T) {
		st, s := newMain(t)
		send(t, s, "conv-other", "loaded")
		wantReport(t, memManager(t, st), "a", "queued")
		wantReport(t, s, "b", "queued") // s loaded before a was admitted: its write conflicts, then merges
		wantStored(t, st, 2, "a", "b")
		wantReport(t, s, "a", "duplicate")
	})
}

func TestDeploymentFailureWriterLeaseHandover(t *testing.T) {
	layouts(t, func(t *testing.T) {
		old := open(t)
		useMain(t, old)
		lease, err := old.AcquireManagerWriterLease(t.Context(), "mgr-1", time.Minute)
		if err != nil || lease == nil {
			t.Fatalf("acquire = %+v, %v", lease, err)
		}
		old.SetWriterLease(lease)
		s := start(t, old)
		wantReport(t, s, "a", "queued")

		next, err := db.Open(t.Context(), os.Getenv(dbtest.Env), db.AllSets)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(next.Close)
		if lease, err = next.TakeoverManagerWriterLease(t.Context(), "mgr-2", time.Minute); err != nil || lease == nil {
			t.Fatalf("take over = %+v, %v", lease, err)
		}
		next.SetWriterLease(lease)
		for range 2 { // the replaced manager keeps nothing of a refused report, so the second is no duplicate
			if status, err := report(s, "server", "", "b"); !errors.Is(err, db.ErrWriterLeaseLost) || status != "" {
				t.Fatalf("report to the replaced manager = %q, %v", status, err)
			}
		}
		wantStored(t, next, 1, "a")
		successor := start(t, next)
		wantReport(t, successor, "a", "duplicate")
		wantReport(t, successor, "b", "queued")
		wantStored(t, next, 2, "a", "b")
	})
}

func TestDeploymentFailureRoutesDoNotShareAnIdentity(t *testing.T) {
	layouts(t, func(t *testing.T) {
		database, now := open(t), time.Now().UTC()
		useMain(t, database)
		database.UseTodoState(statestore.Machine{})
		const todo = "todo_deployment"
		if err := database.CreateTodo(t.Context(), db.TodoRow{ID: todo, Title: "Deployment", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.LinkTodoAgent(t.Context(), todo, "server", "worker", "Deployment", "/work/app", "codex", "", now); err != nil {
			t.Fatal(err)
		}
		s := start(t, database)
		for _, step := range []struct{ machine, todo, want string }{
			{"box", "", "unowned"}, {"server", "", "queued"}, {"server", "", "duplicate"},
			{"box", todo, "unowned"}, {"server", todo, "queued"}, {"server", todo, "duplicate"},
		} {
			if status, err := report(s, step.machine, step.todo, "same"); err != nil || status != step.want {
				t.Fatalf("report from %s for %q = %q, %v; want %q", step.machine, step.todo, status, err, step.want)
			}
		}
		from := []string{}
		for _, w := range wantStored(t, database, 2, "same", "same") {
			from = append(from, w.From)
		}
		if !slices.Equal(from, []string{"deployment_batch", todo}) {
			t.Fatalf("wakes from %v", from)
		}
	})
}
