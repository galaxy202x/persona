package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestEngineReleaseBeforeCompletion(t *testing.T) {
	root := t.TempDir()
	home := setupFixturePersonaHome(t, root)
	dir := filepath.Join(root, "backups")
	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{"execution_mode":"builtin","persona_home":%q,"backup_dir":%q}`, home, dir)), root)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var tick atomic.Int64
	e := newBackupEngine(
		makeFakeBackupExecutor(t, false, 0),
		func() time.Time { return base.Add(time.Duration(tick.Add(1)) * time.Second) },
		func() (string, error) { return root, nil },
	)
	idle := make(chan error, 1)
	done, imm := e.Start(context.Background(), cfg, TriggerKindScheduled, func(phase BackupPhase, o *EngineOutcome) {
		if phase != PhaseIdle {
			return
		}
		if s := e.Snapshot(); s.Running || s.Phase != PhaseIdle || o == nil {
			idle <- fmt.Errorf("idle callback saw snapshot %+v and outcome %v", s, o)
			return
		}
		f, err := os.OpenFile(filepath.Join(dir, ".backup.lock"), os.O_RDWR, 0)
		if err == nil {
			err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			f.Close()
		}
		idle <- err
	})
	if imm != nil {
		t.Fatal(imm)
	}
	first := <-done
	next, imm := e.Start(context.Background(), cfg, TriggerKindScheduled, nil)
	if imm != nil {
		t.Fatal(imm)
	}
	second := <-next
	if err := <-idle; err != nil {
		t.Fatal(err)
	}
	if first.Code != EngineOutcomeOK || second.Code != EngineOutcomeOK {
		t.Fatalf("runs: %+v, %+v", first, second)
	}
}

func TestBackupFilesChronologicalLinkDest(t *testing.T) {
	for _, pair := range [][2]string{
		{"2026-11-01T013000-0400", "2026-11-01T011500-0500"},
		{"2026-11-02T010000+0200", "2026-11-01T220000-0500"},
		{"2026-11-01T010000+0000", "2026-11-01T030000+0200"},
	} {
		root := t.TempDir()
		b := BuiltinConfig{PersonaHome: setupFixturePersonaHome(t, root), BackupDir: filepath.Join(root, "backup")}
		daily := filepath.Join(b.BackupDir, "files", "daily")
		for _, name := range pair {
			if err := os.MkdirAll(filepath.Join(daily, name), 0700); err != nil {
				t.Fatal(err)
			}
		}
		fake := makeFakeBackupExecutor(t, false, 0)
		e := newBackupEngine(fake, nil, nil)
		_, _, _, err := e.backupFiles(context.Background(), b, resolvedTools{Rsync: "rsync"}, "2026-12-01T000000+0000", func(string, ...any) {})
		if err != nil {
			t.Fatal(err)
		}
		args := fake.recorded()[0].Args
		i := slices.Index(args, "--link-dest")
		if i < 0 || i+1 >= len(args) || args[i+1] != filepath.Join(daily, pair[1]) {
			t.Errorf("want link-dest %s, got %v", pair[1], args)
		}
	}
}

func TestPruneDirsMixedOffsets(t *testing.T) {
	rng := rand.New(rand.NewSource(46031))
	for trial := 0; trial < 64; trial++ {
		parent := t.TempDir()
		names := make([]string, 2+rng.Intn(9))
		instant := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
		for i := range names {
			instant = instant.Add(time.Duration(1+rng.Intn(90)) * time.Minute)
			offset := []int{-5, -4, 0, 2, 9}[rng.Intn(5)]
			names[i] = instant.In(time.FixedZone("", offset*3600)).Format(snapshotTimeLayout)
			if err := os.Mkdir(filepath.Join(parent, names[i]), 0700); err != nil {
				t.Fatal(err)
			}
		}
		keep := rng.Intn(len(names) + 2)
		protected := names[rng.Intn(len(names))]
		switch trial % 4 {
		case 0:
			protected = names[0]
			keep = 1
		case 1:
			keep = 0
		case 2:
			protected = ""
		}
		// Reserve a slot for the protected snapshot, then fill from newest to oldest.
		retained := map[string]bool{}
		if keep > 0 && protected != "" {
			retained[protected] = true
		}
		for i := len(names) - 1; i >= 0 && len(retained) < keep; i-- {
			retained[names[i]] = true
		}
		var wantRemoved, wantLeft []string
		for _, name := range names {
			if retained[name] {
				wantLeft = append(wantLeft, filepath.Join(parent, name))
			} else {
				wantRemoved = append(wantRemoved, name)
			}
		}
		removed := pruneDirs(parent, snapDirPattern, keep, protected)
		left := listValidDirs(parent, snapDirPattern)
		if !slices.Equal(removed, wantRemoved) || !slices.Equal(left, wantLeft) {
			t.Fatalf("trial %d keep %d protect %q: removed %v, want %v; left %v, want %v", trial, keep, protected, removed, wantRemoved, left, wantLeft)
		}
	}
}

func parseTestDSN(path, dsn string) (pgConfig, error) {
	data, err := json.Marshal(map[string]string{"database_url": dsn})
	if err != nil {
		return pgConfig{}, err
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		return pgConfig{}, err
	}
	return parsePGConfig(path)
}

func TestPGConfigQueryAndTLS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.json")
	pg, err := parseTestDSN(path, "postgresql:///persona/?host=+%2Ftmp+&port=+65535+&user=reader&password=p%2Bq&sslmode=+verify-full+&sslrootcert=+ca.pem+&sslcert=+client.pem+&sslkey=+client.key+")
	if err != nil {
		t.Fatal(err)
	}
	if pg.Host != "/tmp" || pg.Port != 65535 || pg.User != "reader" || pg.Password != "p+q" || pg.PrimaryDB != "persona" {
		t.Fatalf("unexpected query config: %+v", pg)
	}
	env := pgEnv(pg)
	want := []string{"PGCONNECT_TIMEOUT=10", "PGPASSWORD=p+q", "PGSSLMODE=verify-full", "PGSSLROOTCERT=ca.pem", "PGSSLCERT=client.pem", "PGSSLKEY=client.key"}
	slices.Sort(env)
	slices.Sort(want)
	if !slices.Equal(env, want) {
		t.Fatalf("env %v, want %v", env, want)
	}
	for _, tc := range []struct {
		dsn, host, user, pass string
		port                  int
	}{
		{"postgres://reader:@db.example.com:1/persona?host=ignored&port=bad&user=ignored&password=ignored", "db.example.com", "reader", "", 1},
		{"postgres://reader@/persona/?password=query", "127.0.0.1", "reader", "query", defaultPGPort},
		{"postgres://:value@/persona?user=reader&password=ignored", "127.0.0.1", "reader", "value", defaultPGPort},
	} {
		pg, err := parseTestDSN(path, tc.dsn)
		if err != nil || pg.Host != tc.host || pg.User != tc.user || pg.Password != tc.pass || pg.Port != tc.port || (tc.pass == "" && len(pgEnv(pg)) != 1) {
			t.Errorf("%s: %+v %v", tc.dsn, pg, err)
		}
	}
	for _, mode := range []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"} {
		pg, err := parseTestDSN(path, "postgres://reader@/persona?sslmode="+mode)
		if err != nil || !slices.Contains(pgEnv(pg), "PGSSLMODE="+mode) {
			t.Errorf("mode %s: %v", mode, err)
		}
	}
}

func TestPGConfigInvalidValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.json")
	invalid := []string{
		"postgres://reader@/a/b",
		"postgres://reader@///persona",
		"postgres://-reader@/persona",
		"postgres://reader@-host/persona",
		"postgres://reader:p%00@/persona",
		"postgres://read%0Aer@/persona",
		"postgres:///persona?user=-reader",
		"postgres:///persona?user=+-reader",
		"postgres:///persona?user=+++",
	}
	for _, q := range []string{"host=+-host", "port=0", "port=65536", "port=-1", "port=bad", "sslmode=unknown"} {
		invalid = append(invalid, "postgres://reader@/persona?"+q)
	}
	for _, key := range []string{"host", "user", "password", "sslmode", "sslrootcert", "sslcert", "sslkey"} {
		for _, bad := range []string{"\x00", "\r", "\n"} {
			q := url.Values{"user": {"reader"}}
			q.Set(key, "require"+bad)
			invalid = append(invalid, "postgres:///persona?"+q.Encode())
		}
	}
	for _, dsn := range invalid {
		if _, err := parseTestDSN(path, dsn); err == nil {
			t.Errorf("accepted %q", dsn)
		}
	}
}

func TestListValidDirsSkipsInvalidCalendarDateAndPruneClampsNegativeKeep(t *testing.T) {
	parent := t.TempDir()
	validOld := "2026-11-01T013000-0400"
	validNew := "2026-11-01T011500-0500"
	invalidCal := "2026-99-99T000000+0000"
	for _, name := range []string{validOld, validNew, invalidCal} {
		if err := os.Mkdir(filepath.Join(parent, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := listValidDirs(parent, snapDirPattern)
	want := []string{filepath.Join(parent, validOld), filepath.Join(parent, validNew)}
	if !slices.Equal(got, want) {
		t.Fatalf("listValidDirs = %v, want %v", got, want)
	}
	removed := pruneDirs(parent, snapDirPattern, -3, validNew)
	if !slices.Equal(removed, []string{validOld, validNew}) {
		t.Fatalf("pruneDirs(keep=-3) removed %v, want both valid dirs", removed)
	}
}

func TestPGConfigQueryRoundTripRandomized(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.json")
	rng := rand.New(rand.NewSource(46031))
	alphabet := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 +%&=/"
	modes := []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"}
	for trial := 0; trial < 64; trial++ {
		port := 1 + rng.Intn(65535)
		passLen := 1 + rng.Intn(24)
		passBuf := make([]byte, passLen)
		for i := range passBuf {
			passBuf[i] = alphabet[rng.Intn(len(alphabet))]
		}
		password := string(passBuf)
		mode := modes[rng.Intn(len(modes))]
		q := url.Values{
			"user":     {"reader"},
			"port":     {strconv.Itoa(port)},
			"password": {password},
			"sslmode":  {mode},
		}
		pg, err := parseTestDSN(path, "postgres:///persona/?"+q.Encode())
		if err != nil {
			t.Fatalf("trial %d: parse failed: %v", trial, err)
		}
		env := pgEnv(pg)
		if pg.Port != port || pg.Password != password || pg.SSLMode != mode ||
			!slices.Contains(env, "PGPASSWORD="+password) ||
			!slices.Contains(env, "PGSSLMODE="+mode) {
			t.Fatalf("trial %d: mismatch pg=%+v env=%v", trial, pg, env)
		}
	}
}
