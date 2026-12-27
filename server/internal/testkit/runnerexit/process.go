package runnerexit

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

// CheckStop races the real stop path with the thread identity assignment at startup.
func CheckStop(t *testing.T, mu *sync.Mutex, id *string, stop func(bool)) {
	t.Helper()
	var wg sync.WaitGroup
	wg.Go(func() {
		mu.Lock()
		*id = "fixture"
		mu.Unlock()
	})
	stop(false)
	wg.Wait()
}

// CheckRecovery preserves an existing upstream result and surfaces a missing one.
func CheckRecovery(t *testing.T, finish func(string, error) (string, bool)) {
	t.Helper()
	for _, last := range []string{"", "upstream failure"} {
		failure, registered := finish(last, errors.New("child stopped"))
		if registered || last == "" && !strings.Contains(failure, "child stopped") || last != "" && failure != "" {
			t.Fatalf("last result %q: exit error %q, registered=%v", last, failure, registered)
		}
	}
}

// ExitOnRetry ends a retry without delivering a result.
const ExitOnRetry = `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default"},{"value":"fallback-model"}]}}}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
while IFS= read -r line; do
  case "$line" in *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    count=$(cat "$CLI_FAKE_DIR/attempts" 2>/dev/null || echo 0)
    count=$((count+1))
    echo "$count" > "$CLI_FAKE_DIR/attempts"
    if [ "$count" -eq 1 ]; then
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 503 unavailable"}'
    else
      exit 0 # the recovered turn ends without any result event
    fi ;;
  esac
done
`

// CheckLateProtocolError protects a successful exit from a later control error.
func CheckLateProtocolError(t *testing.T, fail func(), wait func() error) {
	t.Helper()
	fail()
	if err := wait(); err != nil {
		t.Fatalf("protocol error overwrote child result: %v", err)
	}
}
