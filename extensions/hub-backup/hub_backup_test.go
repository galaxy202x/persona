package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeRunner struct {
	calls  []SystemdUnit
	result TriggerResult
}

func (f *fakeRunner) Start(_ context.Context, unit SystemdUnit) TriggerResult {
	f.calls = append(f.calls, unit)
	if !unit.Enabled() {
		return TriggerResult{Outcome: TriggerDisabled}
	}
	return f.result
}

type fakeCmdExec struct {
	mu      sync.Mutex
	missing map[string]bool
	calls   []CommandSpec
	handler func(ctx context.Context, spec CommandSpec) CommandResult
}

func (f *fakeCmdExec) LookPath(name string, _ []string) (string, error) {
	if f.missing[name] {
		return "", errors.New("not found: " + name)
	}
	return "/usr/bin/" + name, nil
}

func (f *fakeCmdExec) Run(ctx context.Context, spec CommandSpec) CommandResult {
	f.mu.Lock()
	f.calls = append(f.calls, spec)
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(ctx, spec)
	}
	return CommandResult{}
}

func (f *fakeCmdExec) recorded() []CommandSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func copyDirRecursive(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
}

func TestConformance(t *testing.T) {
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.json")
	if err := os.WriteFile(statusPath, []byte(`{
		"run": {"last_result": "ok", "last_success": "2026-12-28T03:30:00Z", "last_end": "2026-12-28T03:31:00Z", "last_seconds": 60.0, "consecutive_failures": 0}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	prog := programWithDeps(deps{
		now:       func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) },
		homeDir:   func() (string, error) { return dir, nil },
		readFile:  func(_ string, max int64) ([]byte, error) { return readBoundedFile(statusPath, max) },
		readTail:  readTailLines,
		triggerer: &fakeRunner{result: TriggerResult{Outcome: TriggerStarted}},
		cmdExec:   &fakeCmdExec{},
	})
	exttest.Check(t, manifest, exttest.Serve(t, prog))
}

func TestParseConfigAndBoundaryValidation(t *testing.T) {
	// Default mode is builtin with derived status.json and backup.log under backup_dir.
	cfg, err := ParseConfig(nil, "/home/tester")
	if err != nil {
		t.Fatalf("ParseConfig default failed: %v", err)
	}
	if cfg.Mode != ModeBuiltin {
		t.Fatalf("expected default mode %q, got %q", ModeBuiltin, cfg.Mode)
	}
	if cfg.Builtin.PersonaHome != "/home/tester/.persona" || cfg.Builtin.BackupDir != "/home/tester/backups/persona-hub" {
		t.Fatalf("unexpected default builtin paths: %+v", cfg.Builtin)
	}
	if cfg.StatusFile != "/home/tester/backups/persona-hub/status.json" || cfg.LogFile != "/home/tester/backups/persona-hub/backup.log" {
		t.Fatalf("unexpected derived builtin status/log paths: status=%q log=%q", cfg.StatusFile, cfg.LogFile)
	}
	if cfg.Builtin.Remote.Enabled() {
		t.Fatal("remote should be disabled by default")
	}
	if cfg.StaleAfterHours != defaultStaleAfterHours || cfg.LogTailLines != defaultLogTailLines || !cfg.AlertOnDegraded {
		t.Fatalf("unexpected default numeric/bool config: %+v", cfg)
	}

	// External mode supports custom status_file, empty systemd_unit, and numeric clamping.
	cfgExt, err := ParseConfig(json.RawMessage(`{
		"execution_mode":"external",
		"status_file":"~/b/status.json",
		"systemd_unit":"",
		"stale_after_hours":9999,
		"log_tail_lines":-5,
		"alert_on_degraded":false
	}`), "/home/tester")
	if err != nil {
		t.Fatalf("ParseConfig external failed: %v", err)
	}
	if cfgExt.Mode != ModeExternal || cfgExt.StatusFile != "/home/tester/b/status.json" {
		t.Fatalf("unexpected external config: %+v", cfgExt)
	}
	if cfgExt.SystemdUnit.Enabled() {
		t.Fatal("expected disabled systemd_unit")
	}
	if cfgExt.StaleAfterHours != maxStaleAfterHours || cfgExt.LogTailLines != 0 || cfgExt.AlertOnDegraded {
		t.Fatalf("unexpected clamped fields: %+v", cfgExt)
	}

	// Builtin mode with explicit databases and remote target.
	cfgRemote, err := ParseConfig(json.RawMessage(`{
		"execution_mode":"builtin",
		"databases":"persona, persona_manager, persona",
		"remote_host":"backup-host",
		"remote_dir":"~/backups/hub-mirror",
		"keep_daily_db":7,
		"keep_weekly_db":0,
		"keep_daily_files":5
	}`), "/home/tester")
	if err != nil {
		t.Fatalf("ParseConfig builtin remote failed: %v", err)
	}
	if len(cfgRemote.Builtin.Databases) != 2 || cfgRemote.Builtin.Databases[0].String() != "persona" || cfgRemote.Builtin.Databases[1].String() != "persona_manager" {
		t.Fatalf("unexpected databases: %+v", cfgRemote.Builtin.Databases)
	}
	if !cfgRemote.Builtin.Remote.Enabled() || cfgRemote.Builtin.Remote.Host() != "backup-host" || cfgRemote.Builtin.Remote.Dir() != "backups/hub-mirror" {
		t.Fatalf("unexpected remote target: %+v", cfgRemote.Builtin.Remote)
	}
	if cfgRemote.Builtin.KeepDailyDB != 7 || cfgRemote.Builtin.KeepWeeklyDB != 0 || cfgRemote.Builtin.KeepDailyFiles != 5 {
		t.Fatalf("unexpected retention values: %+v", cfgRemote.Builtin)
	}

	// Overlapping persona_home and backup_dir must be rejected at parse time.
	for _, raw := range []string{
		`{"execution_mode":"builtin","persona_home":"~/.persona","backup_dir":"~/.persona/backups"}`,
		`{"execution_mode":"builtin","persona_home":"~/.persona","backup_dir":"~/.persona"}`,
		`{"execution_mode":"builtin","persona_home":"~/backups/persona-hub/inner","backup_dir":"~/backups/persona-hub"}`,
		`{"execution_mode":"invalid"}`,
	} {
		if _, err := ParseConfig(json.RawMessage(raw), "/home/tester"); err == nil {
			t.Errorf("expected ParseConfig(%s) to fail", raw)
		}
	}

	// Option injection and traversal in remote_host / remote_dir / databases / systemd_unit must fail.
	for _, badHost := range []string{"-oProxyCommand=sh", "host;rm", "host name", "host:22", "../host"} {
		if _, err := ParseRemoteTarget(badHost, "backups/hub"); err == nil {
			t.Errorf("expected ParseRemoteTarget host=%q to fail", badHost)
		}
	}
	for _, badDir := range []string{"/abs/path", "../escape", "a/../b", "dir with space", "a;rm -rf /", "dir/"} {
		if _, err := ParseRemoteTarget("backup-host", badDir); err == nil {
			t.Errorf("expected ParseRemoteTarget dir=%q to fail", badDir)
		}
	}
	for _, badDB := range []string{"-bad", "db;drop", "has space", "a/b"} {
		if _, err := ParseDatabaseList(badDB); err == nil {
			t.Errorf("expected ParseDatabaseList(%q) to fail", badDB)
		}
	}
	for _, bad := range []string{
		"persona-backup",
		"persona-backup.timer",
		"../evil.service",
		"foo.service; rm -rf /",
		"bad space.service",
	} {
		if _, err := ParseSystemdUnit(bad); err == nil {
			t.Errorf("expected ParseSystemdUnit(%q) to fail", bad)
		}
	}
	for _, good := range []string{"", "persona-hub-backup.service", "backup@prod_01.service"} {
		if _, err := ParseSystemdUnit(good); err != nil {
			t.Errorf("expected ParseSystemdUnit(%q) to succeed, got %v", good, err)
		}
	}
}

func TestEvaluateStatusOperatorCommands(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cfg := Config{Mode: ModeExternal, StatusFile: "/tmp/status.json", StaleAfterHours: 6, AlertOnDegraded: true}

	t.Run("healthy", func(t *testing.T) {
		raw := []byte(`{
			"run": {"last_result":"ok","last_success":"2026-12-28T10:00:00Z","last_end":"2026-12-28T10:01:00Z","last_seconds":58.2,"consecutive_failures":0},
			"copy-offsite": {"last_result":"ok","last_success":"2026-12-28T03:35:00Z","last_end":"2026-12-28T03:36:00Z","last_seconds":42.0,"consecutive_failures":0},
			"drill": {"last_result":"ok","last_success":"2026-12-20T04:00:00Z","last_end":"2026-12-20T04:02:00Z","last_seconds":120.0,"consecutive_failures":0}
		}`)
		r := EvaluateStatus(raw, nil, cfg, now)
		if r.Kind != ReportKindOperatorCommands || r.Health != HealthHealthy {
			t.Fatalf("want operator_commands/healthy, got %s/%s (problems=%+v)", r.Kind, r.Health, r.Problems)
		}
		if r.NeedsInboxAlert(cfg) {
			t.Fatal("healthy report should not alert")
		}
	})

	t.Run("stale", func(t *testing.T) {
		raw := []byte(`{
			"run": {"last_result":"ok","last_success":"2026-12-28T01:00:00Z","last_end":"2026-12-28T01:01:00Z","last_seconds":40.0,"consecutive_failures":0}
		}`)
		r := EvaluateStatus(raw, nil, cfg, now)
		if r.Health != HealthStale {
			t.Fatalf("want stale, got %s", r.Health)
		}
		if !r.NeedsInboxAlert(cfg) {
			t.Fatal("stale report must alert")
		}
	})

	t.Run("offsite_degraded", func(t *testing.T) {
		raw := []byte(`{
			"run": {"last_result":"ok","last_success":"2026-12-28T11:00:00Z","last_end":"2026-12-28T11:01:00Z","last_seconds":40.0,"consecutive_failures":0},
			"copy-offsite": {"last_result":"failed","last_failure":"2026-12-28T03:40:00Z","last_end":"2026-12-28T03:40:00Z","consecutive_failures":2,"last_error":"S3 timeout password=topsecret"}
		}`)
		r := EvaluateStatus(raw, nil, cfg, now)
		if r.Health != HealthDegraded || r.RemoteState != ReplicationFailed {
			t.Fatalf("want degraded/remote_failed, got %s/%s", r.Health, r.RemoteState)
		}
		if strings.Contains(r.Problems[0].Detail, "topsecret") {
			t.Fatalf("secret leaked in problem detail: %q", r.Problems[0].Detail)
		}
		if !r.NeedsInboxAlert(cfg) {
			t.Fatal("degraded report should alert when alert_on_degraded=true")
		}
		cfgMuted := cfg
		cfgMuted.AlertOnDegraded = false
		if r.NeedsInboxAlert(cfgMuted) {
			t.Fatal("degraded report should not alert when alert_on_degraded=false")
		}
	})

	t.Run("primary_failed", func(t *testing.T) {
		raw := []byte(`{
			"run": {"last_result":"failed","last_success":"2026-12-28T11:00:00Z","last_failure":"2026-12-28T11:30:00Z","consecutive_failures":1,"last_error":"pg_dump postgres://u:s3cr3t@127.0.0.1:5432/db failed"}
		}`)
		r := EvaluateStatus(raw, nil, cfg, now)
		if r.Health != HealthFailed {
			t.Fatalf("want failed, got %s", r.Health)
		}
		if strings.Contains(r.Problems[0].Detail, "s3cr3t") {
			t.Fatalf("postgres password leaked: %q", r.Problems[0].Detail)
		}
	})
}

func TestEvaluateStatusSnapshotFormat(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cfg := Config{Mode: ModeBuiltin, StatusFile: "/tmp/status.json", StaleAfterHours: 36, AlertOnDegraded: true}

	t.Run("healthy_snapshot", func(t *testing.T) {
		raw := []byte(`{
			"snapshot": "2026-12-28T033000+0800",
			"week": "2026-W53",
			"started_at": "2026-12-28T03:30:00+08:00",
			"local_ok": true,
			"remote_ok": true,
			"error": null,
			"duration_sec": 55.3,
			"db": [
				{"db_name": "persona", "size_bytes": 1922326, "toc_entries": 504},
				{"db_name": "persona_manager", "size_bytes": 217538668, "toc_entries": 1568}
			],
			"local_counts": {"db_daily": 2, "db_weekly": 1, "files_daily": 2, "total_disk": "7.2G"},
			"remote": {"duration_sec": 7.8, "remote_db_daily": "2", "remote_db_weekly": "1", "remote_files_daily": "2", "remote_total_du": "7.2G"}
		}`)
		r := EvaluateStatus(raw, nil, cfg, now)
		if r.Kind != ReportKindSnapshot || r.Health != HealthHealthy {
			t.Fatalf("want snapshot/healthy, got %s/%s (problems=%+v)", r.Kind, r.Health, r.Problems)
		}
		if len(r.Databases) != 2 || r.LocalCounts == nil || r.RemoteCounts == nil || r.RemoteCounts.DBDaily != 2 {
			t.Fatalf("unexpected snapshot parsed fields: %+v", r)
		}
	})

	t.Run("failed_preserves_prior_last_success", func(t *testing.T) {
		raw := []byte(`{
			"snapshot": "2026-12-28T110000+0000",
			"started_at": "2026-12-28T11:00:00Z",
			"last_success_at": "2026-12-27T11:00:00Z",
			"local_ok": false,
			"error": "disk full"
		}`)
		r := EvaluateStatus(raw, nil, cfg, now)
		if r.Health != HealthFailed {
			t.Fatalf("want failed, got %s", r.Health)
		}
		if r.LastSuccess == nil || r.LastSuccess.UTC().Format(time.RFC3339) != "2026-12-27T11:00:00Z" {
			t.Fatalf("expected preserved last_success_at, got %v", r.LastSuccess)
		}
	})

	t.Run("remote_failed_degraded", func(t *testing.T) {
		raw := []byte(`{
			"snapshot": "2026-12-28T033000+0800",
			"started_at": "2026-12-28T03:30:00+08:00",
			"local_ok": true,
			"remote_ok": false,
			"error": "remote_sync: ssh timed out"
		}`)
		r := EvaluateStatus(raw, nil, cfg, now)
		if r.Health != HealthDegraded || r.LocalState != ReplicationOK || r.RemoteState != ReplicationFailed {
			t.Fatalf("want degraded/ok/failed, got %s/%s/%s", r.Health, r.LocalState, r.RemoteState)
		}
	})

	t.Run("missing_and_permission_errors", func(t *testing.T) {
		rMissing := EvaluateStatus(nil, os.ErrNotExist, cfg, now)
		if rMissing.Health != HealthUnconfigured || rMissing.NeedsInboxAlert(cfg) {
			t.Fatalf("missing file should be unconfigured without inbox spam, got %s", rMissing.Health)
		}
		rPerm := EvaluateStatus(nil, os.ErrPermission, cfg, now)
		if rPerm.Health != HealthFailed || !rPerm.SandboxHint {
			t.Fatalf("permission error should be failed with SandboxHint, got %s hint=%v", rPerm.Health, rPerm.SandboxHint)
		}
	})
}

func TestRedactAndTailLines(t *testing.T) {
	in := strings.Join([]string{
		`connect postgres://alice:superpass@127.0.0.1:5432/persona`,
		`Authorization: Bearer abc.def.ghi`,
		`Authorization: Basic dXNlcjpwYXNz`,
		`token=mysecret`,
		`PGPASSWORD=my_pg_pass`,
		`RESTIC_PASSWORD="correct horse battery"`,
		`AWS_SECRET_ACCESS_KEY='two word key'`,
		`{"password": "json horse phrase", "api_key": "quoted secret val"}`,
		`jd_0123456789abcdef sk-1234567890 AKIAIOSFODNN7EXAMPLE`,
	}, " ")
	out := RedactSensitive(in)
	for _, leaked := range []string{
		"superpass", "abc.def.ghi", "dXNlcjpwYXNz", "mysecret",
		"my_pg_pass", "correct", "horse", "battery",
		"two word", "json", "phrase", "quoted secret",
		"jd_0123456789abcdef", "sk-1234567890", "AKIAIOSFODNN7EXAMPLE",
	} {
		if strings.Contains(out, leaked) {
			t.Errorf("RedactSensitive leaked %q in %q", leaked, out)
		}
	}

	// Unterminated quoted secrets (e.g. truncated log lines) must still be redacted without
	// swallowing subsequent safe lines.
	unterminatedCases := []struct {
		name     string
		in       string
		leaks    []string
		preserve []string
	}{
		{
			name:  "unterminated_double_quote_single_token",
			in:    `token:"abc123secret`,
			leaks: []string{"abc123secret"},
		},
		{
			name:  "unterminated_double_quote_with_spaces",
			in:    `password:"correct horse battery`,
			leaks: []string{"correct", "horse", "battery"},
		},
		{
			name:  "unterminated_single_quote_with_spaces",
			in:    `api_key='two word secret`,
			leaks: []string{"two", "word", "secret"},
		},
		{
			name:  "unterminated_trailing_backslash",
			in:    `RESTIC_PASSWORD="trailing\`,
			leaks: []string{"trailing"},
		},
		{
			name:     "multiline_unterminated_preserves_next_line",
			in:       "password:\"line1 secret\nbackup completed cleanly ok=true",
			leaks:    []string{"line1", "secret"},
			preserve: []string{"backup completed cleanly ok=true"},
		},
		{
			name:     "crlf_unterminated_preserves_next_line",
			in:       "token=\"crlf secret\r\nnext_line_safe=1",
			leaks:    []string{"crlf", "secret"},
			preserve: []string{"next_line_safe=1"},
		},
		{
			name:     "closed_json_preserves_neighbor_fields",
			in:       `{"password": "escaped \"inner\" secret", "status": "ok"}`,
			leaks:    []string{"escaped", "inner", "secret"},
			preserve: []string{`"status": "ok"`},
		},
	}
	for _, tc := range unterminatedCases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactSensitive(tc.in)
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactSensitive(%q) leaked %q in %q", tc.in, leak, got)
				}
			}
			for _, want := range tc.preserve {
				if !strings.Contains(got, want) {
					t.Errorf("RedactSensitive(%q) dropped %q in %q", tc.in, want, got)
				}
			}
		})
	}

	// Write a log larger than maxLogReadBytes and verify tail reads cleanly without partial first line.
	dir := t.TempDir()
	logPath := filepath.Join(dir, "backup.log")
	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString("2026-12-28 line padding payload with password=hidden1234567890 text\n")
	}
	b.WriteString("FINAL_MARKER_OK\n")
	if err := os.WriteFile(logPath, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, err := readTailLines(logPath, 5)
	if err != nil {
		t.Fatalf("readTailLines failed: %v", err)
	}
	if len(lines) != 5 || lines[4] != "FINAL_MARKER_OK" {
		t.Fatalf("unexpected tail lines: %#v", lines)
	}
	if strings.Contains(strings.Join(lines, "\n"), "hidden1234567890") {
		t.Fatal("password leaked in tail lines")
	}
}

func TestSystemdRunner(t *testing.T) {
	unit, err := ParseSystemdUnit("persona-backup.service")
	if err != nil {
		t.Fatal(err)
	}

	rMac := &systemdRunner{goos: "darwin"}
	if res := rMac.Start(context.Background(), unit); res.Outcome != TriggerUnsupportedOS {
		t.Fatalf("want unsupported_os, got %+v", res)
	}

	var gotArgs []string
	rLinux := &systemdRunner{
		goos:     "linux",
		lookPath: func(string) (string, error) { return "/usr/bin/systemctl", nil },
		runCmd: func(_ context.Context, name string, args ...string) ([]byte, error) {
			gotArgs = append([]string{name}, args...)
			return nil, nil
		},
	}
	if res := rLinux.Start(context.Background(), unit); res.Outcome != TriggerStarted {
		t.Fatalf("want started, got %+v", res)
	}
	want := "/usr/bin/systemctl --user start --no-block persona-backup.service"
	if strings.Join(gotArgs, " ") != want {
		t.Fatalf("want %q, got %q", want, strings.Join(gotArgs, " "))
	}

	rFail := &systemdRunner{
		goos:     "linux",
		lookPath: func(string) (string, error) { return "/usr/bin/systemctl", nil },
		runCmd: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return []byte("failed with token=secret999"), errors.New("exit status 1")
		},
	}
	resFail := rFail.Start(context.Background(), unit)
	if resFail.Outcome != TriggerFailed || strings.Contains(resFail.Detail, "secret999") {
		t.Fatalf("unexpected fail result: %+v", resFail)
	}
}

func TestConnectorInboxAlertAndSettle(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	currentRaw := []byte(`{"snapshot":"2026-12-28T033000+0800","started_at":"2026-12-28T03:30:00+08:00","local_ok":false,"remote_ok":false,"error":"disk full"}`)

	svc := newService(deps{
		now:       func() time.Time { return now },
		homeDir:   func() (string, error) { return "/home/tester", nil },
		readFile:  func(_ string, _ int64) ([]byte, error) { return currentRaw, nil },
		readTail:  readTailLines,
		triggerer: &fakeRunner{result: TriggerResult{Outcome: TriggerStarted}},
		cmdExec:   &fakeCmdExec{},
	})

	collected1, err := svc.connInboxCollect(context.Background(), wire.ConnectorParams{Contribution: ConnectorID})
	if err != nil {
		t.Fatalf("collect failed: %v", err)
	}
	if len(collected1.Things) != 1 {
		t.Fatalf("want 1 alert thing, got %d", len(collected1.Things))
	}
	thing := collected1.Things[0]
	if thing.Thread != AlertThread || thing.Kind != AlertKind || thing.Tier != wire.ConnectorTierAction || thing.Last == "" {
		t.Fatalf("unexpected alert thing: %+v", thing)
	}

	collected2, err := svc.connInboxCollect(context.Background(), wire.ConnectorParams{Contribution: ConnectorID})
	if err != nil {
		t.Fatal(err)
	}
	if collected2.Things[0].Last != thing.Last {
		t.Fatalf("fingerprint drifted for identical incident: %q vs %q", thing.Last, collected2.Things[0].Last)
	}

	notSettled, err := svc.connInboxSettle(context.Background(), wire.ConnectorSettleParams{Contribution: ConnectorID, Threads: []string{AlertThread}})
	if err != nil || len(notSettled.Settled) != 0 {
		t.Fatalf("expected thread to stay open while failing, got %+v err=%v", notSettled, err)
	}

	currentRaw = []byte(`{"snapshot":"2026-12-28T113000+0800","started_at":"2026-12-28T11:30:00+08:00","local_ok":true,"remote_ok":true,"error":null}`)
	collectedOK, err := svc.connInboxCollect(context.Background(), wire.ConnectorParams{Contribution: ConnectorID})
	if err != nil || len(collectedOK.Things) != 0 {
		t.Fatalf("expected 0 alerts after recovery, got %d err=%v", len(collectedOK.Things), err)
	}
	settled, err := svc.connInboxSettle(context.Background(), wire.ConnectorSettleParams{Contribution: ConnectorID, Threads: []string{AlertThread}})
	if err != nil || settled.Settled[AlertThread] == "" {
		t.Fatalf("expected AlertThread to settle after recovery, got %+v err=%v", settled, err)
	}
}

func TestUIActionsAndConfirmGuard(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	runner := &fakeRunner{result: TriggerResult{Outcome: TriggerStarted}}
	svc := newService(deps{
		now:     func() time.Time { return now },
		homeDir: func() (string, error) { return "/home/tester", nil },
		readFile: func(_ string, _ int64) ([]byte, error) {
			return []byte(`{"run":{"last_result":"ok","last_success":"2026-12-28T11:00:00Z","last_end":"2026-12-28T11:01:00Z","last_seconds":30}}`), nil
		},
		readTail:  readTailLines,
		triggerer: runner,
		cmdExec:   &fakeCmdExec{},
	})
	extCfg, err := ParseConfig(json.RawMessage(`{"execution_mode":"external"}`), "/home/tester")
	if err != nil {
		t.Fatal(err)
	}
	svc.config.Store(&extCfg)

	v, err := svc.renderUI(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Locale: "zh-Hans"}})
	if err != nil {
		t.Fatal(err)
	}
	foundRunBtn := false
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			if item.Action != nil && item.Action.ID == ActionRunBackup {
				foundRunBtn = true
				if item.Action.Confirm == "" {
					t.Fatal("run_backup button must carry explicit confirmation prompt")
				}
			}
		}
	}
	if !foundRunBtn {
		t.Fatal("run_backup button missing when external systemd_unit is enabled")
	}

	res, err := svc.handleAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Action: ActionRunBackup, Locale: "en"}})
	if err != nil {
		t.Fatalf("handleAction run_backup failed: %v", err)
	}
	if len(runner.calls) != 1 || runner.calls[0].String() != defaultSystemdUnit {
		t.Fatalf("unexpected runner calls: %+v", runner.calls)
	}
	if res.View == nil || !strings.Contains(res.Toast, defaultSystemdUnit) {
		t.Fatalf("unexpected action result: %+v", res)
	}

	if _, err := svc.handleAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Action: "bogus"}}); err == nil {
		t.Fatal("expected error for unknown action")
	}
}

func TestManifestDeclaresTriageRulesFallbackEnginesAndSchedules(t *testing.T) {
	var m struct {
		Engines struct {
			Persona           string `json:"persona"`
			ExtensionProtocol int    `json:"extension_protocol"`
		} `json:"engines"`
		Contributes struct {
			Connectors []struct {
				ID           string   `json:"id"`
				Capabilities []string `json:"capabilities"`
			} `json:"connectors"`
			Schedules []struct {
				ID   string `json:"id"`
				Cron string `json:"cron"`
			} `json:"schedules"`
		} `json:"contributes"`
		Configuration struct {
			Properties map[string]struct {
				Type  string `json:"type"`
				Title string `json:"title"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatalf("unmarshal authorManifest: %v", err)
	}
	if m.Engines.Persona == "" || m.Engines.ExtensionProtocol != 1 {
		t.Fatalf("manifest engines must gate fallback behind engines.persona, got %+v", m.Engines)
	}
	prop, ok := m.Configuration.Properties["triage_rules"]
	if !ok || prop.Type != "string" || prop.Title != "分拣规则" {
		t.Fatalf("manifest must declare standard top-level string triage_rules titled 分拣规则, got %+v (ok=%v)", prop, ok)
	}
	if len(m.Contributes.Connectors) != 1 {
		t.Fatalf("expected 1 connector, got %d", len(m.Contributes.Connectors))
	}
	caps := strings.Join(m.Contributes.Connectors[0].Capabilities, ",")
	for _, want := range []string{"status", "inbox", "fallback"} {
		if !strings.Contains(caps, want) {
			t.Fatalf("connector capabilities %q missing %q", caps, want)
		}
	}
	if len(m.Contributes.Schedules) != 1 || m.Contributes.Schedules[0].ID != ScheduleIDDaily || m.Contributes.Schedules[0].Cron == "" {
		t.Fatalf("manifest must declare daily-backup schedule, got %+v", m.Contributes.Schedules)
	}
}

func TestConnectorStatusStaysOKForAlertableStates(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		raw       []byte
		readErr   error
		wantState string
	}{
		{
			name:      "failed_backup_stays_ok_for_inbox_collect",
			raw:       []byte(`{"snapshot":"2026-12-28T033000+0800","started_at":"2026-12-28T03:30:00+08:00","local_ok":false,"remote_ok":false,"error":"pg_dump failed"}`),
			wantState: wire.ConnectorStateOk,
		},
		{
			name:      "stale_backup_stays_ok_for_inbox_collect",
			raw:       []byte(`{"snapshot":"2026-12-20T033000+0800","started_at":"2026-12-20T03:30:00+08:00","local_ok":true,"remote_ok":true,"error":null}`),
			wantState: wire.ConnectorStateOk,
		},
		{
			name:      "degraded_backup_stays_ok_for_inbox_collect",
			raw:       []byte(`{"snapshot":"2026-12-28T113000+0800","started_at":"2026-12-28T11:30:00+08:00","local_ok":true,"remote_ok":false,"error":"ssh timeout"}`),
			wantState: wire.ConnectorStateOk,
		},
		{
			name:      "permission_error_stays_ok_so_alert_still_delivers",
			readErr:   os.ErrPermission,
			wantState: wire.ConnectorStateOk,
		},
		{
			name:      "unconfigured_is_not_configured",
			readErr:   os.ErrNotExist,
			wantState: wire.ConnectorStateNotConfigured,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newService(deps{
				now:       func() time.Time { return now },
				homeDir:   func() (string, error) { return "/home/tester", nil },
				readFile:  func(_ string, _ int64) ([]byte, error) { return tc.raw, tc.readErr },
				readTail:  readTailLines,
				triggerer: &fakeRunner{result: TriggerResult{Outcome: TriggerStarted}},
				cmdExec:   &fakeCmdExec{},
			})
			st, err := svc.connStatus(context.Background(), wire.ConnectorParams{Contribution: ConnectorID})
			if err != nil {
				t.Fatalf("connStatus err: %v", err)
			}
			if st.State != tc.wantState {
				t.Fatalf("want connector state %q, got %q (account=%q err=%q)", tc.wantState, st.State, st.Account, st.Error)
			}
		})
	}
}

func TestConnectorForwardsTriageRules(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	failedRaw := []byte(`{"snapshot":"2026-12-28T033000+0800","started_at":"2026-12-28T03:30:00+08:00","local_ok":false,"remote_ok":false,"error":"disk full"}`)

	svc := newService(deps{
		now:       func() time.Time { return now },
		homeDir:   func() (string, error) { return "/home/tester", nil },
		readFile:  func(_ string, _ int64) ([]byte, error) { return failedRaw, nil },
		readTail:  readTailLines,
		triggerer: &fakeRunner{result: TriggerResult{Outcome: TriggerStarted}},
		cmdExec:   &fakeCmdExec{},
	})
	cfg, err := ParseConfig(json.RawMessage(`{"triage_rules":"Only local DB failure is action; off-site delay is fyi."}`), "/home/tester")
	if err != nil {
		t.Fatal(err)
	}
	svc.config.Store(&cfg)

	res, err := svc.connInboxCollect(context.Background(), wire.ConnectorParams{Contribution: ConnectorID})
	if err != nil || len(res.Things) != 1 {
		t.Fatalf("expected 1 thing, got %d err=%v", len(res.Things), err)
	}
	thing := res.Things[0]
	if thing.Rules != "Only local DB failure is action; off-site delay is fyi." {
		t.Fatalf("unexpected Rules: %q", thing.Rules)
	}
	if thing.Tier != "" {
		t.Fatalf("expected empty Tier when custom triage_rules are set, got %q", thing.Tier)
	}
	if thing.Extra == nil || thing.Extra.RuleTier != wire.ConnectorTierAction {
		t.Fatalf("expected Extra.RuleTier=%q fallback, got %+v", wire.ConnectorTierAction, thing.Extra)
	}
}

func setupFixturePersonaHome(t *testing.T, root string) string {
	t.Helper()
	personaHome := filepath.Join(root, ".persona")
	for _, d := range []string{
		filepath.Join(personaHome, "tls"),
		filepath.Join(personaHome, "data"),
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite := func(rel, content string) {
		if err := os.WriteFile(filepath.Join(personaHome, rel), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("hub.json", `{"database_url":"postgres://pguser:s3cr3tPGPass@127.0.0.1:5432/persona"}`)
	mustWrite("secret.key", "dummy-key")
	mustWrite(filepath.Join("tls", "hub.crt"), "dummy-crt")
	mustWrite(filepath.Join("tls", "hub.key"), "dummy-tls-key")
	mustWrite(filepath.Join("data", "sample.txt"), "hello backup")
	return personaHome
}

func makeFakeBackupExecutor(t *testing.T, remoteFails bool, delay time.Duration) *fakeCmdExec {
	t.Helper()
	return &fakeCmdExec{
		handler: func(ctx context.Context, spec CommandSpec) CommandResult {
			if delay > 0 {
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return CommandResult{ExitCode: -1, Err: ctx.Err()}
				}
			}
			base := filepath.Base(spec.Name)
			switch base {
			case "psql":
				return CommandResult{Stdout: "persona_manager\n"}
			case "pg_dump":
				var outFile, dbName string
				for i := 0; i < len(spec.Args)-1; i++ {
					if spec.Args[i] == "-f" {
						outFile = spec.Args[i+1]
					}
					if spec.Args[i] == "-d" {
						dbName = spec.Args[i+1]
					}
				}
				if outFile == "" {
					return CommandResult{ExitCode: 1, Err: errors.New("missing -f")}
				}
				if err := os.WriteFile(outFile, []byte("PGDMP-fake-"+dbName), 0o600); err != nil {
					return CommandResult{ExitCode: 1, Err: err}
				}
				return CommandResult{}
			case "pg_restore":
				return CommandResult{Stdout: "; header\n1; table a\n2; table b\n3; table c\n4; table d\n5; table e\n6; table f\n"}
			case "pg_dumpall":
				return CommandResult{Stdout: "CREATE ROLE pguser;\n"}
			case "rsync":
				// Local rsync has destination under local filesystem; remote rsync has host:path.
				dst := spec.Args[len(spec.Args)-1]
				src := spec.Args[len(spec.Args)-2]
				if strings.Contains(dst, ":") {
					if remoteFails {
						return CommandResult{ExitCode: 255, Stderr: "ssh connection refused", Err: errors.New("exit 255")}
					}
					return CommandResult{}
				}
				if err := copyDirRecursive(strings.TrimSuffix(src, "/"), strings.TrimSuffix(dst, "/")); err != nil {
					return CommandResult{ExitCode: 1, Stderr: err.Error(), Err: err}
				}
				return CommandResult{}
			case "ssh":
				if remoteFails {
					return CommandResult{ExitCode: 255, Stderr: "ssh: connect to host backup-host timed out", Err: errors.New("exit 255")}
				}
				if strings.Contains(spec.Stdin, "PREV_REMOTE_FILES=") {
					return CommandResult{Stdout: "PREV_REMOTE_FILES=2026-12-27T033000+0000\n"}
				}
				if strings.Contains(spec.Stdin, "REMOTE_TOTAL_DU=") {
					return CommandResult{Stdout: "REMOTE_DB_DAILY=2\nREMOTE_DB_WEEKLY=1\nREMOTE_FILES_DAILY=2\nREMOTE_TOTAL_DU=4.1G\n"}
				}
				return CommandResult{}
			case "du":
				return CommandResult{Stdout: "4.1G\t/backup\n"}
			default:
				return CommandResult{}
			}
		},
	}
}

func TestBuiltinEngineEndToEndLocalAndRemote(t *testing.T) {
	root := t.TempDir()
	personaHome := setupFixturePersonaHome(t, root)
	backupDir := filepath.Join(root, "backups", "persona-hub")

	// Seed two older snapshots to verify retention pruning (keep_daily_db=2, keep_daily_files=2).
	for _, oldSnap := range []string{"2026-12-25T033000+0000", "2026-12-26T033000+0000"} {
		for _, sub := range []string{filepath.Join("db", "daily", oldSnap), filepath.Join("files", "daily", oldSnap)} {
			if err := os.MkdirAll(filepath.Join(backupDir, sub), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}

	now := time.Date(2026, 12, 28, 3, 30, 0, 0, time.UTC)
	execFake := makeFakeBackupExecutor(t, false, 0)
	engine := newBackupEngine(execFake, func() time.Time { return now }, func() (string, error) { return root, nil })

	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{
		"execution_mode":"builtin",
		"persona_home":%q,
		"backup_dir":%q,
		"remote_host":"backup-host",
		"remote_dir":"backups/hub-mirror",
		"keep_daily_db":2,
		"keep_weekly_db":4,
		"keep_daily_files":2
	}`, personaHome, backupDir)), root)
	if err != nil {
		t.Fatalf("ParseConfig failed: %v", err)
	}

	done, imm := engine.Start(context.Background(), cfg, TriggerKindScheduled, nil)
	if imm != nil || done == nil {
		t.Fatalf("expected async run start, got imm=%+v done=%v", imm, done)
	}
	outcome := <-done
	if outcome.Code != EngineOutcomeOK {
		t.Fatalf("expected EngineOutcomeOK, got %+v", outcome)
	}

	// Verify DB dumps, SHA256SUMS, weekly snapshot, symlinks, RESTORE.md, and pruning.
	tsTag := now.Format(snapshotTimeLayout)
	for _, rel := range []string{
		filepath.Join("db", "daily", tsTag, "persona.dump"),
		filepath.Join("db", "daily", tsTag, "persona_manager.dump"),
		filepath.Join("db", "daily", tsTag, "globals.sql"),
		filepath.Join("db", "daily", tsTag, "SHA256SUMS"),
		filepath.Join("db", "weekly", "2026-W53", "persona.dump"),
		filepath.Join("files", "daily", tsTag, "hub.json"),
		"RESTORE.md",
		"status.json",
		"backup.log",
	} {
		if _, err := os.Stat(filepath.Join(backupDir, rel)); err != nil {
			t.Errorf("expected artifact %s to exist: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(backupDir, "db", "daily", "2026-12-25T033000+0000")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected oldest DB snapshot to be pruned, err=%v", err)
	}

	// Verify log never leaks PG password.
	logRaw, err := os.ReadFile(filepath.Join(backupDir, "backup.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logRaw), "s3cr3tPGPass") {
		t.Fatalf("backup.log leaked PG password: %s", string(logRaw))
	}

	// Verify status.json evaluates to HealthHealthy with 2 DBs and local+remote counts.
	statusRaw, err := os.ReadFile(filepath.Join(backupDir, "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	report := EvaluateStatus(statusRaw, nil, cfg, now.Add(5*time.Minute))
	if report.Health != HealthHealthy || report.LocalState != ReplicationOK || report.RemoteState != ReplicationOK {
		t.Fatalf("expected healthy local+remote report, got %+v", report)
	}
	if len(report.Databases) != 2 || report.LocalCounts == nil || report.LocalCounts.DBDaily != 2 || report.RemoteCounts == nil || report.RemoteCounts.TotalDisk != "4.1G" {
		t.Fatalf("unexpected report details: %+v", report)
	}

	// Verify local rsync used --link-dest pointing to the previous snapshot.
	usedLinkDest := false
	for _, c := range execFake.recorded() {
		if filepath.Base(c.Name) == "rsync" && slices.Contains(c.Args, "--link-dest") {
			usedLinkDest = true
			break
		}
	}
	if !usedLinkDest {
		t.Fatal("expected rsync to pass --link-dest when previous snapshot exists")
	}
}

func TestBuiltinEngineRemoteFailurePreservesLocalAndDegrades(t *testing.T) {
	root := t.TempDir()
	personaHome := setupFixturePersonaHome(t, root)
	backupDir := filepath.Join(root, "backups", "persona-hub")
	now := time.Date(2026, 12, 28, 3, 30, 0, 0, time.UTC)

	execFake := makeFakeBackupExecutor(t, true, 0)
	engine := newBackupEngine(execFake, func() time.Time { return now }, func() (string, error) { return root, nil })
	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{
		"execution_mode":"builtin",
		"persona_home":%q,
		"backup_dir":%q,
		"remote_host":"backup-host",
		"remote_dir":"backups/hub-mirror"
	}`, personaHome, backupDir)), root)
	if err != nil {
		t.Fatal(err)
	}

	done, imm := engine.Start(context.Background(), cfg, TriggerKindManual, nil)
	if imm != nil || done == nil {
		t.Fatalf("unexpected start failure: %+v", imm)
	}
	outcome := <-done
	if outcome.Code != EngineOutcomeRemoteDegraded {
		t.Fatalf("want %q, got %+v", EngineOutcomeRemoteDegraded, outcome)
	}
	raw, err := os.ReadFile(filepath.Join(backupDir, "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	report := EvaluateStatus(raw, nil, cfg, now.Add(time.Minute))
	if report.Health != HealthDegraded || report.LocalState != ReplicationOK || report.RemoteState != ReplicationFailed {
		t.Fatalf("want degraded/ok/failed, got %s/%s/%s", report.Health, report.LocalState, report.RemoteState)
	}
	if !report.NeedsInboxAlert(cfg) {
		t.Fatal("expected degraded backup to emit Inbox alert")
	}
}

func TestBuiltinEngineConcurrentRejectionAndRunningUI(t *testing.T) {
	root := t.TempDir()
	personaHome := setupFixturePersonaHome(t, root)
	backupDir := filepath.Join(root, "backups", "persona-hub")
	now := time.Date(2026, 12, 28, 3, 30, 0, 0, time.UTC)

	execFake := makeFakeBackupExecutor(t, false, 80*time.Millisecond)
	svc := newService(deps{
		now:       func() time.Time { return now },
		homeDir:   func() (string, error) { return root, nil },
		readFile:  readBoundedFile,
		readTail:  readTailLines,
		triggerer: &fakeRunner{},
		cmdExec:   execFake,
	})
	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{
		"execution_mode":"builtin",
		"persona_home":%q,
		"backup_dir":%q
	}`, personaHome, backupDir)), root)
	if err != nil {
		t.Fatal(err)
	}
	svc.config.Store(&cfg)

	done, imm := svc.engine.Start(context.Background(), cfg, TriggerKindManual, nil)
	if imm != nil || done == nil {
		t.Fatalf("first start failed: %+v", imm)
	}
	// Second concurrent start must be rejected cleanly.
	done2, imm2 := svc.engine.Start(context.Background(), cfg, TriggerKindManual, nil)
	if done2 != nil || imm2 == nil || imm2.Code != EngineOutcomeAlreadyRunning {
		t.Fatalf("expected already_running, got done=%v imm=%+v", done2, imm2)
	}

	// While running, UI overview card and detail page show running state with 10s refresh and no duplicate run button.
	card, err := svc.renderUI(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: OverviewID, Locale: "zh-Hans"}})
	if err != nil {
		t.Fatal(err)
	}
	if card.RefreshAfter != 10 {
		t.Fatalf("expected RefreshAfter=10 while running, got %d", card.RefreshAfter)
	}
	page, err := svc.renderUI(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Locale: "en"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, sec := range page.Sections {
		for _, item := range sec.Items {
			if item.Action != nil && item.Action.ID == ActionRunBackup {
				t.Fatal("run_backup button should be hidden while a backup is already running")
			}
		}
	}

	outcome := <-done
	if outcome.Code != EngineOutcomeOK {
		t.Fatalf("expected EngineOutcomeOK after completion, got %+v", outcome)
	}
}

func TestScheduleRunBuiltinAndExternal(t *testing.T) {
	root := t.TempDir()
	personaHome := setupFixturePersonaHome(t, root)
	backupDir := filepath.Join(root, "backups", "persona-hub")
	now := time.Date(2026, 12, 28, 3, 30, 0, 0, time.UTC)

	t.Run("builtin_schedule_completes_within_rpc_window", func(t *testing.T) {
		svc := newService(deps{
			now:       func() time.Time { return now },
			homeDir:   func() (string, error) { return root, nil },
			readFile:  readBoundedFile,
			readTail:  readTailLines,
			triggerer: &fakeRunner{},
			cmdExec:   makeFakeBackupExecutor(t, false, 0),
		})
		cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{
			"execution_mode":"builtin",
			"persona_home":%q,
			"backup_dir":%q
		}`, personaHome, backupDir)), root)
		if err != nil {
			t.Fatal(err)
		}
		svc.config.Store(&cfg)

		_, err = svc.handleSchedule(context.Background(), nil, wire.ScheduleRunParams{
			Contribution: ScheduleIDDaily,
			Run:          "20261228T033000Z-abc",
			Attempt:      1,
			Language:     "zh-Hans",
		})
		if err != nil {
			t.Fatalf("builtin schedule failed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(backupDir, "status.json")); err != nil {
			t.Fatalf("expected status.json after scheduled backup: %v", err)
		}
	})

	t.Run("builtin_schedule_preflight_failure_records_status_and_preserves_prior_success", func(t *testing.T) {
		badExec := makeFakeBackupExecutor(t, false, 0)
		badExec.missing = map[string]bool{"pg_dump": true}
		svc := newService(deps{
			now:       func() time.Time { return now.Add(24 * time.Hour) },
			homeDir:   func() (string, error) { return root, nil },
			readFile:  readBoundedFile,
			readTail:  readTailLines,
			triggerer: &fakeRunner{},
			cmdExec:   badExec,
		})
		cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{
			"execution_mode":"builtin",
			"persona_home":%q,
			"backup_dir":%q
		}`, personaHome, backupDir)), root)
		if err != nil {
			t.Fatal(err)
		}
		svc.config.Store(&cfg)

		_, err = svc.handleSchedule(context.Background(), nil, wire.ScheduleRunParams{Contribution: ScheduleIDDaily})
		if err == nil {
			t.Fatal("expected preflight error when pg_dump is missing")
		}
		raw, readErr := os.ReadFile(filepath.Join(backupDir, "status.json"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		rep := EvaluateStatus(raw, nil, cfg, now.Add(24*time.Hour))
		if rep.Health != HealthFailed || rep.LastSuccess == nil {
			t.Fatalf("expected HealthFailed with preserved LastSuccess, got %s lastSuccess=%v", rep.Health, rep.LastSuccess)
		}
	})

	t.Run("external_schedule_triggers_systemd_or_noop_when_readonly", func(t *testing.T) {
		runner := &fakeRunner{result: TriggerResult{Outcome: TriggerStarted}}
		svc := newService(deps{
			now:       func() time.Time { return now },
			homeDir:   func() (string, error) { return root, nil },
			readFile:  readBoundedFile,
			readTail:  readTailLines,
			triggerer: runner,
			cmdExec:   &fakeCmdExec{},
		})
		extCfg, err := ParseConfig(json.RawMessage(`{"execution_mode":"external","systemd_unit":"persona-backup.service"}`), root)
		if err != nil {
			t.Fatal(err)
		}
		svc.config.Store(&extCfg)
		if _, err := svc.handleSchedule(context.Background(), nil, wire.ScheduleRunParams{Contribution: ScheduleIDDaily}); err != nil {
			t.Fatalf("external schedule failed: %v", err)
		}
		if len(runner.calls) != 1 || runner.calls[0].String() != "persona-backup.service" {
			t.Fatalf("unexpected runner calls: %+v", runner.calls)
		}

		// Read-only external mode is a clean no-op.
		roCfg, err := ParseConfig(json.RawMessage(`{"execution_mode":"external","systemd_unit":""}`), root)
		if err != nil {
			t.Fatal(err)
		}
		svc.config.Store(&roCfg)
		if _, err := svc.handleSchedule(context.Background(), nil, wire.ScheduleRunParams{Contribution: ScheduleIDDaily}); err != nil {
			t.Fatalf("read-only external schedule should be no-op, got %v", err)
		}
		if len(runner.calls) != 1 {
			t.Fatalf("read-only mode should not invoke triggerer, got %d calls", len(runner.calls))
		}
	})
}
