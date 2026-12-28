//persona:layer library
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	backupHardTimeout   = 30 * time.Minute
	sshStepTimeout      = 3 * time.Minute
	sshQuickTimeout     = 30 * time.Second
	maxBackupLogBytes   = 2 * 1024 * 1024
	trimmedLogKeepBytes = 256 * 1024
	minVerifiedTOCItems = 5
	snapshotTimeLayout  = "2006-01-02T150405-0700"
	defaultPGPort       = 5432
	managerCompanionDB  = "persona_manager"
	scheduleRPCWaitCap  = 90 * time.Second
	scheduleRPCGrace    = 10 * time.Second
)

var (
	snapDirPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{6}[+-]\d{4}$`)
	weekDirPattern = regexp.MustCompile(`^\d{4}-W\d{2}$`)
	pgDirPattern   = regexp.MustCompile(`^pg(\d+)$`)

	rsyncExcludes = []string{
		"/update/",
		"/scratch/",
		"/releases/",
		"/bin/",
		"/backups/",
		"/bin-staging/",
		"/run/",
		"/logs/",
		"/cache/",
		"/tmp/",
		"/finished-terminal-tails/",
		"/runtime-packages/",
		"/assistant/tmp/",
		"/assistant/scratch/",
		"/assistant/tmp_img/",
		"/extensions/cache/",
		"/extensions/markets/",
		"/extensions/run/",
		"/extensions/staging/",
		"*.sock",
		"*.lock",
		"*.sock.run",
		"/node-spool.jsonl",
		"/.heavy-disk-pressure.json",
	}

	sshBatchArgs = []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
	}
)

// BackupPhase is the closed sum type representing the live phase of an in-flight built-in backup.
type BackupPhase string

const (
	PhaseIdle      BackupPhase = "idle"
	PhasePreflight BackupPhase = "preflight"
	PhasePostgres  BackupPhase = "postgres"
	PhaseFiles     BackupPhase = "files"
	PhasePrune     BackupPhase = "prune"
	PhaseRemote    BackupPhase = "remote"
)

// BackupTriggerKind distinguishes scheduled vs manual runs.
type BackupTriggerKind string

const (
	TriggerKindManual    BackupTriggerKind = "manual"
	TriggerKindScheduled BackupTriggerKind = "scheduled"
)

// RunSnapshot is a lock-free point-in-time view of whether a built-in backup is currently running.
type RunSnapshot struct {
	Running   bool
	Phase     BackupPhase
	Trigger   BackupTriggerKind
	StartedAt time.Time
}

// EngineOutcomeCode classifies the final result of a built-in backup run.
type EngineOutcomeCode string

const (
	EngineOutcomeOK              EngineOutcomeCode = "ok"
	EngineOutcomeRemoteDegraded  EngineOutcomeCode = "remote_sync_failed"
	EngineOutcomeFailed          EngineOutcomeCode = "backup_failed"
	EngineOutcomeAlreadyRunning  EngineOutcomeCode = "already_running"
	EngineOutcomePreflightFailed EngineOutcomeCode = "preflight_failed"
	EngineOutcomeSandboxBlocked  EngineOutcomeCode = "sandbox_blocked"
)

// EngineOutcome is the final typed result of one built-in backup execution.
type EngineOutcome struct {
	Code        EngineOutcomeCode
	Detail      string
	SnapshotID  string
	DurationSec float64
	SandboxHint bool
}

// CommandSpec describes one external command invocation with explicit argv (never shell-interpolated).
type CommandSpec struct {
	Name  string
	Args  []string
	Env   []string
	Stdin string
}

// CommandResult captures stdout, stderr, and exit status from one external command.
type CommandResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Err      error
}

// CommandExecutor runs host commands and locates binaries (abstracted for unit testing).
type CommandExecutor interface {
	LookPath(name string, extraDirs []string) (string, error)
	Run(ctx context.Context, spec CommandSpec) CommandResult
}

type osCommandExecutor struct{}

func (osCommandExecutor) LookPath(name string, extraDirs []string) (string, error) {
	for _, dir := range extraDirs {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		info, err := os.Stat(cand)
		if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return cand, nil
		}
	}
	return exec.LookPath(name)
}

func (osCommandExecutor) Run(ctx context.Context, spec CommandSpec) CommandResult {
	cmd := exec.CommandContext(ctx, spec.Name, spec.Args...)
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	if spec.Stdin != "" {
		cmd.Stdin = strings.NewReader(spec.Stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return CommandResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: exitCode,
		Err:      err,
	}
}

// pgConfig is the parsed PostgreSQL connection target from <persona_home>/hub.json.
type pgConfig struct {
	Host        string
	Port        int
	User        string
	Password    string
	PrimaryDB   string
	SSLMode     string
	SSLRootCert string
	SSLCert     string
	SSLKey      string
}

type resolvedTools struct {
	PGDump    string
	PGDumpAll string
	PGRestore string
	Psql      string // optional, used only for companion DB auto-discovery
	Rsync     string
	SSH       string // required only when Remote.Enabled()
	DU        string // optional, used for physical disk summary
}

type dbDumpRecord struct {
	DBName     string `json:"db_name"`
	Filename   string `json:"filename"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
	TOCEntries int    `json:"toc_entries"`
}

type localCountsRecord struct {
	DBDaily    int    `json:"db_daily"`
	DBWeekly   int    `json:"db_weekly"`
	FilesDaily int    `json:"files_daily"`
	TotalDisk  string `json:"total_disk"`
}

type remoteSyncRecord struct {
	PrevLinkDest     *string `json:"prev_link_dest"`
	DurationSec      float64 `json:"duration_sec"`
	RemoteDBDaily    int     `json:"remote_db_daily"`
	RemoteDBWeekly   int     `json:"remote_db_weekly"`
	RemoteFilesDaily int     `json:"remote_files_daily"`
	RemoteTotalDU    string  `json:"remote_total_du"`
}

type snapshotStatusPayload struct {
	Snapshot             string             `json:"snapshot"`
	Week                 string             `json:"week"`
	StartedAt            string             `json:"started_at"`
	LastSuccessAt        string             `json:"last_success_at,omitempty"`
	LocalOK              bool               `json:"local_ok"`
	RemoteOK             *bool              `json:"remote_ok,omitempty"`
	Error                *string            `json:"error"`
	DB                   []dbDumpRecord     `json:"db,omitempty"`
	DBCreatedWeekly      bool               `json:"db_created_weekly,omitempty"`
	FilesLogicalBytes    int64              `json:"files_logical_bytes,omitempty"`
	FilesVanishedWarning bool               `json:"files_vanished_warning,omitempty"`
	LocalCounts          *localCountsRecord `json:"local_counts,omitempty"`
	Remote               *remoteSyncRecord  `json:"remote,omitempty"`
	DurationSec          float64            `json:"duration_sec"`
}

// BackupEngine executes native Persona Hub backups with process-local and OS flock exclusion.
type BackupEngine struct {
	exec    CommandExecutor
	now     func() time.Time
	homeDir func() (string, error)

	mu   sync.Mutex
	snap RunSnapshot
}

func newBackupEngine(exec CommandExecutor, now func() time.Time, homeDir func() (string, error)) *BackupEngine {
	if exec == nil {
		exec = osCommandExecutor{}
	}
	if now == nil {
		now = time.Now
	}
	if homeDir == nil {
		homeDir = os.UserHomeDir
	}
	return &BackupEngine{
		exec:    exec,
		now:     now,
		homeDir: homeDir,
	}
}

// Snapshot returns the current in-flight run state for UI rendering.
func (e *BackupEngine) Snapshot() RunSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snap
}

func (e *BackupEngine) setPhase(phase BackupPhase) {
	e.mu.Lock()
	if e.snap.Running {
		e.snap.Phase = phase
	}
	e.mu.Unlock()
}

// preflightResult holds validated host resources acquired before launching the backup goroutine.
type preflightResult struct {
	pg       pgConfig
	tools    resolvedTools
	lockFile *os.File
}

// Start validates host prerequisites synchronously, acquires the exclusive lock, and launches
// the backup asynchronously. The returned channel yields exactly one EngineOutcome when finished.
// If preflight fails or a backup is already active, done is nil and immediate holds the outcome.
func (e *BackupEngine) Start(
	lifeCtx context.Context,
	cfg Config,
	trigger BackupTriggerKind,
	onChange func(phase BackupPhase, done *EngineOutcome),
) (done <-chan EngineOutcome, immediate *EngineOutcome) {
	if cfg.Mode != ModeBuiltin {
		return nil, &EngineOutcome{
			Code:   EngineOutcomePreflightFailed,
			Detail: "built-in backup engine is only active when execution_mode is builtin",
		}
	}

	e.mu.Lock()
	if e.snap.Running {
		e.mu.Unlock()
		return nil, &EngineOutcome{
			Code:   EngineOutcomeAlreadyRunning,
			Detail: "another backup run is already in progress",
		}
	}
	started := e.now()
	e.snap = RunSnapshot{
		Running:   true,
		Phase:     PhasePreflight,
		Trigger:   trigger,
		StartedAt: started,
	}
	e.mu.Unlock()

	pre, preErr := e.preflight(cfg.Builtin)
	if preErr != nil {
		e.mu.Lock()
		e.snap = RunSnapshot{Phase: PhaseIdle}
		e.mu.Unlock()
		return nil, preErr
	}

	if onChange != nil {
		onChange(PhasePreflight, nil)
	}

	ch := make(chan EngineOutcome, 1)
	if lifeCtx == nil {
		lifeCtx = context.Background()
	}

	go func() {
		release := sync.OnceFunc(func() {
			_ = syscall.Flock(int(pre.lockFile.Fd()), syscall.LOCK_UN)
			_ = pre.lockFile.Close()
			e.mu.Lock()
			e.snap = RunSnapshot{Phase: PhaseIdle}
			e.mu.Unlock()
		})

		runCtx, cancel := context.WithTimeout(lifeCtx, backupHardTimeout)
		var outcome EngineOutcome
		func() {
			defer func() {
				if r := recover(); r != nil {
					detail := RedactSensitive(fmt.Sprintf("backup panic: %v", r))
					if pre.pg.Password != "" {
						detail = strings.ReplaceAll(detail, pre.pg.Password, "[REDACTED]")
					}
					outcome = EngineOutcome{
						Code:   EngineOutcomeFailed,
						Detail: detail,
					}
				}
			}()
			outcome = e.execute(runCtx, cfg.Builtin, pre.pg, pre.tools, started, func(p BackupPhase) {
				e.setPhase(p)
				if onChange != nil {
					onChange(p, nil)
				}
			})
		}()
		cancel()
		release()
		if onChange != nil {
			o := outcome
			func() {
				defer func() { _ = recover() }()
				onChange(PhaseIdle, &o)
			}()
		}
		ch <- outcome
		close(ch)
	}()

	return ch, nil
}

func (e *BackupEngine) preflight(b BuiltinConfig) (preflightResult, *EngineOutcome) {
	if err := os.MkdirAll(b.BackupDir, 0o700); err != nil {
		sandbox := errors.Is(err, os.ErrPermission)
		code := EngineOutcomePreflightFailed
		if sandbox {
			code = EngineOutcomeSandboxBlocked
		}
		return preflightResult{}, &EngineOutcome{
			Code:        code,
			Detail:      fmt.Sprintf("create backup_dir: %s", RedactSensitive(err.Error())),
			SandboxHint: sandbox,
		}
	}
	_ = os.Chmod(b.BackupDir, 0o700)

	lockPath := filepath.Join(b.BackupDir, ".backup.lock")
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		sandbox := errors.Is(err, os.ErrPermission)
		code := EngineOutcomePreflightFailed
		if sandbox {
			code = EngineOutcomeSandboxBlocked
		}
		return preflightResult{}, &EngineOutcome{
			Code:        code,
			Detail:      fmt.Sprintf("open backup lock: %s", RedactSensitive(err.Error())),
			SandboxHint: sandbox,
		}
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lf.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return preflightResult{}, &EngineOutcome{
				Code:   EngineOutcomeAlreadyRunning,
				Detail: "another backup process holds .backup.lock",
			}
		}
		return preflightResult{}, &EngineOutcome{
			Code:   EngineOutcomePreflightFailed,
			Detail: fmt.Sprintf("acquire backup lock: %s", RedactSensitive(err.Error())),
		}
	}

	hubJSONPath := filepath.Join(b.PersonaHome, "hub.json")
	pg, err := parsePGConfig(hubJSONPath)
	if err != nil {
		sandbox := errors.Is(err, os.ErrPermission)
		code := EngineOutcomePreflightFailed
		if sandbox {
			code = EngineOutcomeSandboxBlocked
		}
		detail := RedactSensitive(err.Error())
		e.recordPreflightFailure(b, detail)
		_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
		_ = lf.Close()
		return preflightResult{}, &EngineOutcome{
			Code:        code,
			Detail:      detail,
			SandboxHint: sandbox,
		}
	}

	home, _ := e.homeDir()
	tools, err := e.resolveTools(b, home)
	if err != nil {
		detail := RedactSensitive(err.Error())
		e.recordPreflightFailure(b, detail)
		_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
		_ = lf.Close()
		return preflightResult{}, &EngineOutcome{
			Code:   EngineOutcomePreflightFailed,
			Detail: detail,
		}
	}

	return preflightResult{pg: pg, tools: tools, lockFile: lf}, nil
}

func (e *BackupEngine) recordPreflightFailure(b BuiltinConfig, detail string) {
	now := e.now()
	tsTag := now.Format(snapshotTimeLayout)
	isoYear, isoWeek := now.ISOWeek()
	weekTag := fmt.Sprintf("%04d-W%02d", isoYear, isoWeek)
	statusPath := filepath.Join(b.BackupDir, "status.json")
	logPath := filepath.Join(b.BackupDir, "backup.log")
	prevSuccess := readPriorLastSuccess(statusPath)

	msg := RedactSensitive(detail)
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = fmt.Fprintf(f, "[%s] ERROR backup preflight failed: %s\n", now.Format("2006-01-02 15:04:05-0700"), msg)
		_ = f.Close()
	}

	payload := snapshotStatusPayload{
		Snapshot:      tsTag,
		Week:          weekTag,
		StartedAt:     now.Format(time.RFC3339),
		LastSuccessAt: prevSuccess,
		LocalOK:       false,
		Error:         &msg,
	}
	_ = e.writeStatus(context.Background(), statusPath, payload, BuiltinConfig{}, resolvedTools{})
}

func (e *BackupEngine) resolveTools(b BuiltinConfig, home string) (resolvedTools, error) {
	pgDirs := pgSearchDirs(b.PgBinDir, home)
	commonDirs := make([]string, 0, len(pgDirs)+1)
	if home != "" {
		commonDirs = append(commonDirs, filepath.Join(home, ".local", "bin"))
	}
	commonDirs = append(commonDirs, pgDirs...)

	var t resolvedTools
	var err error
	if t.PGDump, err = e.exec.LookPath("pg_dump", pgDirs); err != nil {
		return resolvedTools{}, errors.New("required binary not found: pg_dump (configure pg_bin_dir or install PostgreSQL client tools)")
	}
	if t.PGDumpAll, err = e.exec.LookPath("pg_dumpall", pgDirs); err != nil {
		return resolvedTools{}, errors.New("required binary not found: pg_dumpall")
	}
	if t.PGRestore, err = e.exec.LookPath("pg_restore", pgDirs); err != nil {
		return resolvedTools{}, errors.New("required binary not found: pg_restore")
	}
	t.Psql, _ = e.exec.LookPath("psql", pgDirs)
	if t.Rsync, err = e.exec.LookPath("rsync", commonDirs); err != nil {
		return resolvedTools{}, errors.New("required binary not found: rsync")
	}
	if b.Remote.Enabled() {
		if t.SSH, err = e.exec.LookPath("ssh", commonDirs); err != nil {
			return resolvedTools{}, errors.New("required binary not found: ssh (needed when remote_host is configured)")
		}
	}
	t.DU, _ = e.exec.LookPath("du", commonDirs)
	return t, nil
}

func pgSearchDirs(explicitDir, home string) []string {
	var dirs []string
	if explicitDir != "" {
		dirs = append(dirs, explicitDir)
	}
	if home != "" {
		toolsRoot := filepath.Join(home, ".local", "share", "persona-tools")
		if entries, err := os.ReadDir(toolsRoot); err == nil {
			type pgCand struct {
				ver int
				dir string
			}
			var cands []pgCand
			for _, ent := range entries {
				if !ent.IsDir() {
					continue
				}
				m := pgDirPattern.FindStringSubmatch(ent.Name())
				if len(m) != 2 {
					continue
				}
				v, err := strconv.Atoi(m[1])
				if err != nil {
					continue
				}
				cands = append(cands, pgCand{ver: v, dir: filepath.Join(toolsRoot, ent.Name(), "bin")})
			}
			sort.Slice(cands, func(i, j int) bool { return cands[i].ver > cands[j].ver })
			for _, c := range cands {
				dirs = append(dirs, c.dir)
			}
		}
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	return dirs
}

func parsePGConfig(hubJSONPath string) (pgConfig, error) {
	raw, err := readBoundedFile(hubJSONPath, maxStatusFileBytes)
	if err != nil {
		return pgConfig{}, fmt.Errorf("read hub.json: %w", err)
	}
	var doc struct {
		DatabaseURL string `json:"database_url"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return pgConfig{}, fmt.Errorf("parse hub.json: %w", err)
	}
	if strings.TrimSpace(doc.DatabaseURL) == "" {
		return pgConfig{}, errors.New("hub.json missing database_url")
	}
	u, err := url.Parse(doc.DatabaseURL)
	if err != nil {
		return pgConfig{}, errors.New("hub.json contains invalid database_url")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "postgres" && scheme != "postgresql" {
		return pgConfig{}, fmt.Errorf("unsupported database_url scheme %q", u.Scheme)
	}
	q := u.Query()
	host := u.Hostname()
	if host == "" {
		host = q.Get("host")
	}
	port := defaultPGPort
	p := u.Port()
	if p == "" {
		p = strings.TrimSpace(q.Get("port"))
	}
	if p != "" {
		parsedPort, err := strconv.Atoi(p)
		if err != nil || parsedPort <= 0 || parsedPort > 65535 {
			return pgConfig{}, errors.New("hub.json database_url has invalid port")
		}
		port = parsedPort
	}
	user := u.User.Username()
	if user == "" {
		user = q.Get("user")
	}
	pass, hasPassword := u.User.Password()
	if !hasPassword {
		pass = q.Get("password")
	}
	mode, rootCert, cert, key := q.Get("sslmode"), q.Get("sslrootcert"), q.Get("sslcert"), q.Get("sslkey")
	for _, value := range []string{host, user, pass, mode, rootCert, cert, key} {
		if strings.ContainsAny(value, "\x00\r\n") {
			return pgConfig{}, errors.New("hub.json database_url contains invalid control characters")
		}
	}
	host = strings.TrimSpace(host)
	if host == "" {
		host = "127.0.0.1"
	}
	trimmedUser := strings.TrimSpace(user)
	if strings.HasPrefix(host, "-") || strings.HasPrefix(trimmedUser, "-") {
		return pgConfig{}, errors.New("hub.json database_url has invalid host or user")
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "", "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		return pgConfig{}, errors.New("hub.json database_url has invalid sslmode")
	}
	primaryDB := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/")
	if trimmedUser == "" || primaryDB == "" {
		return pgConfig{}, errors.New("hub.json database_url missing user or database name")
	}
	if _, err := ParseDBName(primaryDB); err != nil {
		return pgConfig{}, fmt.Errorf("hub.json database_url: %w", err)
	}
	return pgConfig{
		Host:        host,
		Port:        port,
		User:        user,
		Password:    pass,
		PrimaryDB:   primaryDB,
		SSLMode:     mode,
		SSLRootCert: strings.TrimSpace(rootCert),
		SSLCert:     strings.TrimSpace(cert),
		SSLKey:      strings.TrimSpace(key),
	}, nil
}

func (e *BackupEngine) execute(
	ctx context.Context,
	b BuiltinConfig,
	pg pgConfig,
	tools resolvedTools,
	started time.Time,
	setPhase func(BackupPhase),
) EngineOutcome {
	t0 := time.Now()
	tsTag := started.Format(snapshotTimeLayout)
	isoYear, isoWeek := started.ISOWeek()
	weekTag := fmt.Sprintf("%04d-W%02d", isoYear, isoWeek)

	logPath := filepath.Join(b.BackupDir, "backup.log")
	statusPath := filepath.Join(b.BackupDir, "status.json")
	restorePath := filepath.Join(b.BackupDir, "RESTORE.md")
	prevSuccess := readPriorLastSuccess(statusPath)

	trimLogIfOversized(logPath)
	logLine := func(format string, args ...any) {
		msg := RedactSensitive(fmt.Sprintf(format, args...))
		line := fmt.Sprintf("[%s] %s\n", e.now().Format("2006-01-02 15:04:05-0700"), msg)
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		_, _ = f.WriteString(line)
		_ = f.Close()
	}

	payload := snapshotStatusPayload{
		Snapshot:      tsTag,
		Week:          weekTag,
		StartedAt:     started.Format(time.RFC3339),
		LastSuccessAt: prevSuccess,
		LocalOK:       false,
	}

	logLine("=== Starting Persona Hub built-in backup: snapshot=%s week=%s ===", tsTag, weekTag)

	// Phase 1: PostgreSQL dumps + TOC verification + SHA256SUMS.
	setPhase(PhasePostgres)
	dbNames := e.resolveDatabases(ctx, b, pg, tools)
	localDBDir, dbRecords, createdWeekly, err := e.backupPostgres(ctx, b, pg, tools, dbNames, tsTag, weekTag, logLine)
	if err != nil {
		errText := RedactSensitive(err.Error())
		payload.Error = &errText
		payload.DurationSec = roundTenth(time.Since(t0).Seconds())
		logLine("ERROR backup failed (postgres): %s", errText)
		_ = e.writeStatus(ctx, statusPath, payload, b, tools)
		return EngineOutcome{
			Code:        EngineOutcomeFailed,
			Detail:      errText,
			SnapshotID:  tsTag,
			DurationSec: payload.DurationSec,
		}
	}

	// Phase 2: Persona home incremental rsync --link-dest snapshot.
	setPhase(PhaseFiles)
	localFilesDir, filesBytes, vanished, err := e.backupFiles(ctx, b, tools, tsTag, logLine)
	if err != nil {
		errText := RedactSensitive(err.Error())
		payload.Error = &errText
		payload.DurationSec = roundTenth(time.Since(t0).Seconds())
		logLine("ERROR backup failed (files): %s", errText)
		_ = e.writeStatus(ctx, statusPath, payload, b, tools)
		return EngineOutcome{
			Code:        EngineOutcomeFailed,
			Detail:      errText,
			SnapshotID:  tsTag,
			DurationSec: payload.DurationSec,
		}
	}

	// Phase 3: Local retention pruning, RESTORE.md, and disk usage.
	setPhase(PhasePrune)
	prunedDBD := pruneDirs(filepath.Join(b.BackupDir, "db", "daily"), snapDirPattern, b.KeepDailyDB, tsTag)
	prunedDBW := pruneDirs(filepath.Join(b.BackupDir, "db", "weekly"), weekDirPattern, b.KeepWeeklyDB, weekTag)
	prunedFiles := pruneDirs(filepath.Join(b.BackupDir, "files", "daily"), snapDirPattern, b.KeepDailyFiles, tsTag)
	if len(prunedDBD)+len(prunedDBW)+len(prunedFiles) > 0 {
		logLine("Local pruned: db_daily=%d db_weekly=%d files_daily=%d", len(prunedDBD), len(prunedDBW), len(prunedFiles))
	}
	_ = ensureRestoreDoc(restorePath)
	localDisk := e.measureDiskUsage(ctx, tools, b.BackupDir)

	payload.LocalOK = true
	payload.LastSuccessAt = payload.StartedAt
	payload.DB = dbRecords
	payload.DBCreatedWeekly = createdWeekly
	payload.FilesLogicalBytes = filesBytes
	payload.FilesVanishedWarning = vanished
	payload.LocalCounts = &localCountsRecord{
		DBDaily:    len(listValidDirs(filepath.Join(b.BackupDir, "db", "daily"), snapDirPattern)),
		DBWeekly:   len(listValidDirs(filepath.Join(b.BackupDir, "db", "weekly"), weekDirPattern)),
		FilesDaily: len(listValidDirs(filepath.Join(b.BackupDir, "files", "daily"), snapDirPattern)),
		TotalDisk:  localDisk,
	}

	// Phase 4: Optional off-site SSH incremental replication.
	if b.Remote.Enabled() {
		setPhase(PhaseRemote)
		remoteRec, rerr := e.syncToRemote(ctx, b, tools, tsTag, weekTag, localDBDir, localFilesDir, restorePath, logLine)
		if rerr != nil {
			f := false
			errText := RedactSensitive("remote_sync: " + rerr.Error())
			payload.RemoteOK = &f
			payload.Error = &errText
			payload.DurationSec = roundTenth(time.Since(t0).Seconds())
			logLine("ERROR remote sync failed (local backup succeeded): %s", errText)
			_ = e.writeStatus(ctx, statusPath, payload, b, tools)
			return EngineOutcome{
				Code:        EngineOutcomeRemoteDegraded,
				Detail:      errText,
				SnapshotID:  tsTag,
				DurationSec: payload.DurationSec,
			}
		}
		t := true
		payload.RemoteOK = &t
		payload.Remote = remoteRec
	}

	payload.DurationSec = roundTenth(time.Since(t0).Seconds())
	_ = e.writeStatus(ctx, statusPath, payload, b, tools)
	logLine("=== Backup completed cleanly in %.1fs (local=%s) ===", payload.DurationSec, nonEmptyStr(localDisk, "n/a"))
	return EngineOutcome{
		Code:        EngineOutcomeOK,
		SnapshotID:  tsTag,
		DurationSec: payload.DurationSec,
	}
}

func (e *BackupEngine) resolveDatabases(ctx context.Context, b BuiltinConfig, pg pgConfig, tools resolvedTools) []string {
	if len(b.Databases) > 0 {
		out := make([]string, 0, len(b.Databases))
		for _, d := range b.Databases {
			out = append(out, d.String())
		}
		return out
	}
	dbs := []string{pg.PrimaryDB}
	if pg.PrimaryDB != managerCompanionDB && tools.Psql != "" {
		qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		res := e.exec.Run(qCtx, CommandSpec{
			Name: tools.Psql,
			Args: []string{
				"-h", pg.Host,
				"-p", strconv.Itoa(pg.Port),
				"-U", pg.User,
				"-d", pg.PrimaryDB,
				"-Atq",
				"-c", "SELECT datname FROM pg_database WHERE datname = 'persona_manager' AND datistemplate = false",
			},
			Env: pgEnv(pg),
		})
		if res.Err == nil && strings.TrimSpace(res.Stdout) == managerCompanionDB {
			dbs = append(dbs, managerCompanionDB)
		}
	}
	return dbs
}

func pgEnv(pg pgConfig) []string {
	env := []string{"PGCONNECT_TIMEOUT=10"}
	if pg.Password != "" {
		env = append(env, "PGPASSWORD="+pg.Password)
	}
	if pg.SSLMode != "" {
		env = append(env, "PGSSLMODE="+pg.SSLMode)
	}
	if pg.SSLRootCert != "" {
		env = append(env, "PGSSLROOTCERT="+pg.SSLRootCert)
	}
	if pg.SSLCert != "" {
		env = append(env, "PGSSLCERT="+pg.SSLCert)
	}
	if pg.SSLKey != "" {
		env = append(env, "PGSSLKEY="+pg.SSLKey)
	}
	return env
}

func (e *BackupEngine) backupPostgres(
	ctx context.Context,
	b BuiltinConfig,
	pg pgConfig,
	tools resolvedTools,
	dbNames []string,
	tsTag, weekTag string,
	logLine func(string, ...any),
) (string, []dbDumpRecord, bool, error) {
	dailyDir := filepath.Join(b.BackupDir, "db", "daily")
	weeklyDir := filepath.Join(b.BackupDir, "db", "weekly")
	if err := os.MkdirAll(dailyDir, 0o700); err != nil {
		return "", nil, false, err
	}
	if err := os.MkdirAll(weeklyDir, 0o700); err != nil {
		return "", nil, false, err
	}
	cleanupStaging(dailyDir)
	cleanupStaging(weeklyDir)

	staging := filepath.Join(dailyDir, ".staging-"+tsTag)
	if err := os.Mkdir(staging, 0o700); err != nil {
		return "", nil, false, err
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = os.RemoveAll(staging)
		}
	}()

	env := pgEnv(pg)
	records := make([]dbDumpRecord, 0, len(dbNames))
	sumLines := make([]string, 0, len(dbNames)+1)

	for _, dbName := range dbNames {
		tDB := time.Now()
		outFile := filepath.Join(staging, dbName+".dump")
		res := e.exec.Run(ctx, CommandSpec{
			Name: tools.PGDump,
			Args: []string{
				"-h", pg.Host,
				"-p", strconv.Itoa(pg.Port),
				"-U", pg.User,
				"-d", dbName,
				"-Fc",
				"-Z", "6",
				"--no-owner",
				"-f", outFile,
			},
			Env: env,
		})
		if res.Err != nil {
			return "", nil, false, fmt.Errorf("pg_dump failed for %s (rc=%d): %s", dbName, res.ExitCode, truncateRunes(strings.TrimSpace(RedactSensitive(res.Stderr)), 260))
		}
		_ = os.Chmod(outFile, 0o600)

		chk := e.exec.Run(ctx, CommandSpec{
			Name: tools.PGRestore,
			Args: []string{"--list", outFile},
		})
		if chk.Err != nil {
			return "", nil, false, fmt.Errorf("pg_restore --list failed for %s: %s", dbName, truncateRunes(strings.TrimSpace(RedactSensitive(chk.Stderr)), 260))
		}
		tocEntries := countTOCEntries(chk.Stdout)
		if tocEntries < minVerifiedTOCItems {
			return "", nil, false, fmt.Errorf("suspiciously small TOC (%d entries) for %s", tocEntries, dbName)
		}

		digest, sizeBytes, err := sha256File(outFile)
		if err != nil {
			return "", nil, false, fmt.Errorf("hash %s dump: %w", dbName, err)
		}
		records = append(records, dbDumpRecord{
			DBName:     dbName,
			Filename:   dbName + ".dump",
			SizeBytes:  sizeBytes,
			SHA256:     digest,
			TOCEntries: tocEntries,
		})
		sumLines = append(sumLines, fmt.Sprintf("%s  %s.dump", digest, dbName))
		logLine("DB dump OK: %s (%.2f MiB, %d TOC entries, %.1fs)", dbName, float64(sizeBytes)/(1024*1024), tocEntries, time.Since(tDB).Seconds())
	}

	gres := e.exec.Run(ctx, CommandSpec{
		Name: tools.PGDumpAll,
		Args: []string{
			"-h", pg.Host,
			"-p", strconv.Itoa(pg.Port),
			"-U", pg.User,
			"--globals-only",
		},
		Env: env,
	})
	if gres.Err != nil || strings.TrimSpace(gres.Stdout) == "" {
		return "", nil, false, fmt.Errorf("pg_dumpall --globals-only failed (rc=%d): %s", gres.ExitCode, truncateRunes(strings.TrimSpace(RedactSensitive(gres.Stderr)), 260))
	}
	globalsPath := filepath.Join(staging, "globals.sql")
	if err := os.WriteFile(globalsPath, []byte(gres.Stdout), 0o600); err != nil {
		return "", nil, false, fmt.Errorf("write globals.sql: %w", err)
	}
	gDigest, _, err := sha256File(globalsPath)
	if err != nil {
		return "", nil, false, fmt.Errorf("hash globals.sql: %w", err)
	}
	sumLines = append(sumLines, fmt.Sprintf("%s  globals.sql", gDigest))

	sumsPath := filepath.Join(staging, "SHA256SUMS")
	if err := os.WriteFile(sumsPath, []byte(strings.Join(sumLines, "\n")+"\n"), 0o600); err != nil {
		return "", nil, false, fmt.Errorf("write SHA256SUMS: %w", err)
	}

	finalDir := filepath.Join(dailyDir, tsTag)
	if err := os.Rename(staging, finalDir); err != nil {
		return "", nil, false, fmt.Errorf("promote db snapshot: %w", err)
	}
	succeeded = true
	_ = atomicSymlink(filepath.Join(b.BackupDir, "db", "latest"), filepath.Join("daily", tsTag))

	createdWeekly := false
	if b.KeepWeeklyDB > 0 {
		weeklyTarget := filepath.Join(weeklyDir, weekTag)
		if _, err := os.Stat(weeklyTarget); errors.Is(err, os.ErrNotExist) {
			wStaging := filepath.Join(weeklyDir, ".staging-"+weekTag)
			if err := os.Mkdir(wStaging, 0o700); err == nil {
				linked := true
				if entries, err := os.ReadDir(finalDir); err == nil {
					for _, ent := range entries {
						if err := os.Link(filepath.Join(finalDir, ent.Name()), filepath.Join(wStaging, ent.Name())); err != nil {
							linked = false
							break
						}
					}
				} else {
					linked = false
				}
				if linked && os.Rename(wStaging, weeklyTarget) == nil {
					createdWeekly = true
					logLine("Created weekly DB snapshot: %s", weekTag)
				} else {
					_ = os.RemoveAll(wStaging)
				}
			}
		}
	}

	return finalDir, records, createdWeekly, nil
}

func (e *BackupEngine) backupFiles(
	ctx context.Context,
	b BuiltinConfig,
	tools resolvedTools,
	tsTag string,
	logLine func(string, ...any),
) (string, int64, bool, error) {
	dailyDir := filepath.Join(b.BackupDir, "files", "daily")
	if err := os.MkdirAll(dailyDir, 0o700); err != nil {
		return "", 0, false, err
	}
	cleanupStaging(dailyDir)

	prevDirs := listValidDirs(dailyDir, snapDirPattern)
	prevSnap := ""
	if len(prevDirs) > 0 {
		prevSnap = prevDirs[len(prevDirs)-1]
	}

	staging := filepath.Join(dailyDir, ".staging-"+tsTag)
	if err := os.Mkdir(staging, 0o700); err != nil {
		return "", 0, false, err
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = os.RemoveAll(staging)
		}
	}()

	args := []string{"-a", "--delete", "--no-specials", "--no-devices"}
	for _, pat := range rsyncExcludes {
		args = append(args, "--exclude", pat)
	}
	if prevSnap != "" {
		args = append(args, "--link-dest", prevSnap)
	}
	args = append(args, b.PersonaHome+string(filepath.Separator), staging+string(filepath.Separator))

	tFiles := time.Now()
	res := e.exec.Run(ctx, CommandSpec{Name: tools.Rsync, Args: args})
	vanished := res.ExitCode == 24
	if res.ExitCode != 0 && !vanished {
		return "", 0, false, fmt.Errorf("local rsync failed (rc=%d): %s", res.ExitCode, truncateRunes(strings.TrimSpace(RedactSensitive(res.Stderr)), 320))
	}

	// Verify critical identity files landed in the snapshot whenever they exist in source.
	if _, err := os.Stat(filepath.Join(staging, "hub.json")); err != nil {
		return "", 0, false, errors.New("critical path missing from snapshot: hub.json")
	}
	for _, rel := range []string{"secret.key", filepath.Join("tls", "hub.crt"), filepath.Join("tls", "hub.key"), "data"} {
		if _, srcErr := os.Stat(filepath.Join(b.PersonaHome, rel)); srcErr == nil {
			if _, dstErr := os.Stat(filepath.Join(staging, rel)); dstErr != nil {
				return "", 0, false, fmt.Errorf("critical Persona path missing from snapshot: %s", rel)
			}
		}
	}

	finalDir := filepath.Join(dailyDir, tsTag)
	if err := os.Rename(staging, finalDir); err != nil {
		return "", 0, false, fmt.Errorf("promote files snapshot: %w", err)
	}
	succeeded = true
	_ = atomicSymlink(filepath.Join(b.BackupDir, "files", "latest"), filepath.Join("daily", tsTag))

	logicalBytes := dirLogicalBytes(finalDir)
	prevName := "none"
	if prevSnap != "" {
		prevName = filepath.Base(prevSnap)
	}
	logLine("Files snapshot OK: %s (%.2f GiB logical, link-dest=%s, vanished=%v, %.1fs)",
		tsTag, float64(logicalBytes)/(1024*1024*1024), prevName, vanished, time.Since(tFiles).Seconds())
	return finalDir, logicalBytes, vanished, nil
}

// Static remote scripts invoked via `bash -se -- <validated positional args>`.
// Dynamic values are never interpolated into shell source.
const remotePrepScript = `
umask 077
root="$HOME/$1"
mkdir -p "$root/db/daily" "$root/db/weekly" "$root/files/daily"
chmod 700 "$root" "$root/db" "$root/files"
rm -rf "$root/db/daily"/.staging-* "$root/db/weekly"/.staging-* "$root/files/daily"/.staging-*
prev=$(ls -1 "$root/files/daily" 2>/dev/null | grep -E '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{6}[+-][0-9]{4}$' | sort | tail -1 || true)
printf 'PREV_REMOTE_FILES=%s\n' "$prev"
`

const remotePromoteDBScript = `
umask 077
root="$HOME/$1"
ts="$2"
week="$3"
keep_weekly="$4"
cd "$root/db/daily/.staging-$ts"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum -c SHA256SUMS >/dev/null
elif command -v shasum >/dev/null 2>&1; then
  shasum -a 256 -c SHA256SUMS >/dev/null
else
  echo "missing sha256sum/shasum" >&2
  exit 1
fi
cd "$root/db"
mv "daily/.staging-$ts" "daily/$ts"
ln -sfn "daily/$ts" latest.tmp
if mv -Tf latest.tmp latest 2>/dev/null; then :; else rm -f latest && mv -f latest.tmp latest; fi
if [ "$keep_weekly" -gt 0 ] && [ ! -e "weekly/$week" ]; then
  mkdir -p "weekly/.staging-$week"
  if cp -al "daily/$ts"/* "weekly/.staging-$week/" 2>/dev/null; then
    :
  else
    cp -pR "daily/$ts"/* "weekly/.staging-$week/"
  fi
  mv "weekly/.staging-$week" "weekly/$week"
fi
`

const remotePromoteFilesAndPruneScript = `
umask 077
root="$HOME/$1"
ts="$2"
week="$3"
keep_db_daily="$4"
keep_db_weekly="$5"
keep_files_daily="$6"

cd "$root/files"
test -f "daily/.staging-$ts/hub.json"
mv "daily/.staging-$ts" "daily/$ts"
ln -sfn "daily/$ts" latest.tmp
if mv -Tf latest.tmp latest 2>/dev/null; then :; else rm -f latest && mv -f latest.tmp latest; fi

prune_keep() {
  local dir="$1" pat="$2" keep="$3" prot="$4"
  local items count drop
  items=$(ls -1 "$dir" 2>/dev/null | grep -E "$pat" | sort || true)
  count=$(printf '%s\n' "$items" | sed '/^$/d' | wc -l | tr -d ' ')
  if [ "$count" -gt "$keep" ]; then
    drop=$((count - keep))
    if [ "$keep" -gt 0 ] && [ -n "$prot" ]; then
      items=$(printf '%s\n' "$items" | awk -v prot="$prot" '$0 != "" && $0 != prot')
    else
      items=$(printf '%s\n' "$items" | sed '/^$/d')
    fi
    printf '%s\n' "$items" | head -n "$drop" | while IFS= read -r name; do
      [ -z "$name" ] && continue
      rm -rf "$dir/$name"
    done
  fi
}

prune_keep "$root/db/daily" '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{6}[+-][0-9]{4}$' "$keep_db_daily" "$ts"
if [ "$keep_db_weekly" -eq 0 ]; then
  prune_keep "$root/db/weekly" '^[0-9]{4}-W[0-9]{2}$' 0 ""
else
  prune_keep "$root/db/weekly" '^[0-9]{4}-W[0-9]{2}$' "$keep_db_weekly" "$week"
fi
prune_keep "$root/files/daily" '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{6}[+-][0-9]{4}$' "$keep_files_daily" "$ts"

printf 'REMOTE_DB_DAILY=%s\n' "$(ls -1 "$root/db/daily" | grep -Ec '^[0-9]{4}-' || true)"
printf 'REMOTE_DB_WEEKLY=%s\n' "$(ls -1 "$root/db/weekly" | grep -Ec '^[0-9]{4}-W' || true)"
printf 'REMOTE_FILES_DAILY=%s\n' "$(ls -1 "$root/files/daily" | grep -Ec '^[0-9]{4}-' || true)"
printf 'REMOTE_TOTAL_DU=%s\n' "$(du -sh "$root" 2>/dev/null | awk '{print $1}' || true)"
`

func (e *BackupEngine) runRemoteScript(ctx context.Context, sshBin string, host string, script string, posArgs ...string) CommandResult {
	stepCtx, cancel := context.WithTimeout(ctx, sshStepTimeout)
	defer cancel()
	args := make([]string, 0, len(sshBatchArgs)+len(posArgs)+5)
	args = append(args, sshBatchArgs...)
	args = append(args, "--", host, "bash", "-se", "--")
	args = append(args, posArgs...)
	return e.exec.Run(stepCtx, CommandSpec{
		Name:  sshBin,
		Args:  args,
		Stdin: script,
	})
}

func (e *BackupEngine) syncToRemote(
	ctx context.Context,
	b BuiltinConfig,
	tools resolvedTools,
	tsTag, weekTag, localDBDir, localFilesDir, restorePath string,
	logLine func(string, ...any),
) (*remoteSyncRecord, error) {
	t0 := time.Now()
	host := b.Remote.Host()
	remoteDir := b.Remote.Dir()

	// 1. Prepare remote directories and discover latest remote files snapshot.
	prep := e.runRemoteScript(ctx, tools.SSH, host, remotePrepScript, remoteDir)
	if prep.Err != nil {
		return nil, fmt.Errorf("remote prep on %s failed (rc=%d): %s", host, prep.ExitCode, truncateRunes(strings.TrimSpace(RedactSensitive(prep.Stderr)), 240))
	}
	prevRemote := ""
	for _, ln := range strings.Split(prep.Stdout, "\n") {
		if val, ok := strings.CutPrefix(ln, "PREV_REMOTE_FILES="); ok {
			cand := strings.TrimSpace(val)
			if snapDirPattern.MatchString(cand) {
				prevRemote = cand
			}
		}
	}

	sshTransport := buildSSHTransport(tools.SSH)

	// 2. Push DB snapshot to remote staging.
	dbStaging := fmt.Sprintf("%s:%s/db/daily/.staging-%s/", host, remoteDir, tsTag)
	resDB := e.exec.Run(ctx, CommandSpec{
		Name: tools.Rsync,
		Args: []string{"-a", "-e", sshTransport, localDBDir + string(filepath.Separator), dbStaging},
	})
	if resDB.Err != nil {
		return nil, fmt.Errorf("remote DB rsync failed (rc=%d): %s", resDB.ExitCode, truncateRunes(strings.TrimSpace(RedactSensitive(resDB.Stderr)), 240))
	}

	// 3. Verify remote SHA256SUMS and promote atomically.
	promDB := e.runRemoteScript(ctx, tools.SSH, host, remotePromoteDBScript, remoteDir, tsTag, weekTag, strconv.Itoa(b.KeepWeeklyDB))
	if promDB.Err != nil {
		return nil, fmt.Errorf("remote DB verify/promote failed (rc=%d): %s", promDB.ExitCode, truncateRunes(strings.TrimSpace(RedactSensitive(promDB.Stderr)), 240))
	}

	// 4. Push frozen local files snapshot with --link-dest.
	filesStaging := fmt.Sprintf("%s:%s/files/daily/.staging-%s/", host, remoteDir, tsTag)
	fArgs := []string{"-a", "--delete", "-e", sshTransport}
	if prevRemote != "" {
		fArgs = append(fArgs, "--link-dest", "../"+prevRemote)
	}
	fArgs = append(fArgs, localFilesDir+string(filepath.Separator), filesStaging)
	resFiles := e.exec.Run(ctx, CommandSpec{Name: tools.Rsync, Args: fArgs})
	if resFiles.Err != nil {
		return nil, fmt.Errorf("remote files rsync failed (rc=%d): %s", resFiles.ExitCode, truncateRunes(strings.TrimSpace(RedactSensitive(resFiles.Stderr)), 240))
	}

	// 5. Promote remote files snapshot and apply matching retention pruning.
	promFiles := e.runRemoteScript(
		ctx, tools.SSH, host, remotePromoteFilesAndPruneScript,
		remoteDir, tsTag, weekTag,
		strconv.Itoa(b.KeepDailyDB),
		strconv.Itoa(b.KeepWeeklyDB),
		strconv.Itoa(b.KeepDailyFiles),
	)
	if promFiles.Err != nil {
		return nil, fmt.Errorf("remote files promote/prune failed (rc=%d): %s", promFiles.ExitCode, truncateRunes(strings.TrimSpace(RedactSensitive(promFiles.Stderr)), 240))
	}

	// Best-effort copy RESTORE.md to remote root.
	if _, err := os.Stat(restorePath); err == nil {
		qCtx, cancel := context.WithTimeout(ctx, sshQuickTimeout)
		_ = e.exec.Run(qCtx, CommandSpec{
			Name: tools.Rsync,
			Args: []string{"-a", "-e", sshTransport, restorePath, fmt.Sprintf("%s:%s/RESTORE.md", host, remoteDir)},
		})
		cancel()
	}

	rec := &remoteSyncRecord{
		DurationSec: roundTenth(time.Since(t0).Seconds()),
	}
	if prevRemote != "" {
		p := prevRemote
		rec.PrevLinkDest = &p
	}
	for _, ln := range strings.Split(promFiles.Stdout, "\n") {
		k, v, ok := strings.Cut(ln, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "REMOTE_DB_DAILY":
			rec.RemoteDBDaily, _ = strconv.Atoi(v)
		case "REMOTE_DB_WEEKLY":
			rec.RemoteDBWeekly, _ = strconv.Atoi(v)
		case "REMOTE_FILES_DAILY":
			rec.RemoteFilesDaily, _ = strconv.Atoi(v)
		case "REMOTE_TOTAL_DU":
			rec.RemoteTotalDU = v
		}
	}

	logLine("Remote sync OK (%s:~/%s, link-dest=%s, total=%s, %.1fs)",
		host, remoteDir, nonEmptyStr(prevRemote, "none"), nonEmptyStr(rec.RemoteTotalDU, "n/a"), rec.DurationSec)
	return rec, nil
}

func (e *BackupEngine) writeStatus(
	ctx context.Context,
	statusPath string,
	payload snapshotStatusPayload,
	b BuiltinConfig,
	tools resolvedTools,
) error {
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := statusPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, statusPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	// Best-effort copy status.json to remote mirror.
	if b.Remote.Enabled() && tools.Rsync != "" && tools.SSH != "" {
		qCtx, cancel := context.WithTimeout(ctx, sshQuickTimeout)
		defer cancel()
		sshTransport := buildSSHTransport(tools.SSH)
		_ = e.exec.Run(qCtx, CommandSpec{
			Name: tools.Rsync,
			Args: []string{"-a", "-e", sshTransport, statusPath, fmt.Sprintf("%s:%s/status.json", b.Remote.Host(), b.Remote.Dir())},
		})
	}
	return nil
}

func (e *BackupEngine) measureDiskUsage(ctx context.Context, tools resolvedTools, dir string) string {
	if tools.DU == "" {
		return ""
	}
	qCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res := e.exec.Run(qCtx, CommandSpec{Name: tools.DU, Args: []string{"-sh", dir}})
	if res.Err != nil {
		return ""
	}
	fields := strings.Fields(res.Stdout)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func readPriorLastSuccess(statusPath string) string {
	raw, err := readBoundedFile(statusPath, maxStatusFileBytes)
	if err != nil {
		return ""
	}
	var prev struct {
		LocalOK       bool   `json:"local_ok"`
		StartedAt     string `json:"started_at"`
		LastSuccessAt string `json:"last_success_at"`
	}
	if err := json.Unmarshal(raw, &prev); err != nil {
		return ""
	}
	if prev.LocalOK && strings.TrimSpace(prev.StartedAt) != "" {
		return strings.TrimSpace(prev.StartedAt)
	}
	return strings.TrimSpace(prev.LastSuccessAt)
}

func countTOCEntries(out string) int {
	n := 0
	for _, ln := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(ln)
		if trimmed != "" && !strings.HasPrefix(trimmed, ";") {
			n++
		}
	}
	return n
}

func sha256File(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func atomicSymlink(linkPath, targetRel string) error {
	tmp := filepath.Join(filepath.Dir(linkPath), fmt.Sprintf(".%s.tmp.%d", filepath.Base(linkPath), os.Getpid()))
	_ = os.Remove(tmp)
	if err := os.Symlink(targetRel, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, linkPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func cleanupStaging(parent string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".staging-") {
			_ = os.RemoveAll(filepath.Join(parent, ent.Name()))
		}
	}
}

func listValidDirs(parent string, pat *regexp.Regexp) []string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil
	}
	if pat == snapDirPattern {
		type snapEntry struct {
			name string
			at   time.Time
		}
		var snaps []snapEntry
		for _, ent := range entries {
			if !ent.IsDir() || !pat.MatchString(ent.Name()) {
				continue
			}
			at, err := time.Parse(snapshotTimeLayout, ent.Name())
			if err != nil {
				continue
			}
			snaps = append(snaps, snapEntry{name: ent.Name(), at: at})
		}
		slices.SortFunc(snaps, func(a, b snapEntry) int {
			if order := a.at.Compare(b.at); order != 0 {
				return order
			}
			return strings.Compare(a.name, b.name)
		})
		out := make([]string, 0, len(snaps))
		for _, s := range snaps {
			out = append(out, filepath.Join(parent, s.name))
		}
		return out
	}
	var names []string
	for _, ent := range entries {
		if ent.IsDir() && pat.MatchString(ent.Name()) {
			names = append(names, ent.Name())
		}
	}
	slices.Sort(names)
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, filepath.Join(parent, name))
	}
	return out
}

func pruneDirs(parent string, pat *regexp.Regexp, keep int, protected string) []string {
	if keep < 0 {
		keep = 0
	}
	dirs := listValidDirs(parent, pat)
	if len(dirs) <= keep {
		return nil
	}
	dropCount := len(dirs) - keep
	var removed []string
	for _, d := range dirs {
		if len(removed) == dropCount {
			break
		}
		name := filepath.Base(d)
		if keep > 0 && protected != "" && name == protected {
			continue
		}
		if err := os.RemoveAll(d); err == nil {
			removed = append(removed, name)
		}
	}
	return removed
}

func dirLogicalBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func trimLogIfOversized(logPath string) {
	info, err := os.Stat(logPath)
	if err != nil || info.Size() <= maxBackupLogBytes {
		return
	}
	f, err := os.Open(logPath)
	if err != nil {
		return
	}
	offset := info.Size() - trimmedLogKeepBytes
	if offset < 0 {
		offset = 0
	}
	_, _ = f.Seek(offset, io.SeekStart)
	tail, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		return
	}
	if idx := bytes.IndexByte(tail, '\n'); idx >= 0 && idx+1 < len(tail) {
		tail = tail[idx+1:]
	}
	tmp := logPath + ".tmp"
	if err := os.WriteFile(tmp, tail, 0o600); err == nil {
		_ = os.Rename(tmp, logPath)
	}
}

func ensureRestoreDoc(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	const doc = `# Persona Hub Backup Restore Guide

This backup directory is managed by the Persona ` + "`hub-backup`" + ` extension.

## Directory layout

- ` + "`db/latest/`" + ` (symlink to ` + "`db/daily/<timestamp>/`" + `): PostgreSQL custom-format dumps (` + "`*.dump`" + `), ` + "`globals.sql`" + `, and ` + "`SHA256SUMS`" + `.
- ` + "`db/weekly/<YYYY-Www>/`" + `: Hardlinked weekly PostgreSQL retention snapshots.
- ` + "`files/latest/`" + ` (symlink to ` + "`files/daily/<timestamp>/`" + `): Incremental hardlinked copy of ` + "`~/.persona`" + ` (identity keys, TLS certificates, ` + "`hub.json`" + `, uploads, profiles, installed extensions and data).
- ` + "`status.json`" + ` / ` + "`backup.log`" + `: Latest backup status and redacted run log.

## Cold recovery steps

1. Stop ` + "`personad`" + ` on the target Hub host so no writes race with restore.
2. Verify database archive checksums:
   ` + "```bash" + `
   (cd db/latest && sha256sum -c SHA256SUMS)
   ` + "```" + `
3. Restore ` + "`~/.persona`" + ` files (preserving permissions):
   ` + "```bash" + `
   rsync -a files/latest/ ~/.persona/
   ` + "```" + `
4. Start PostgreSQL, restore cluster globals (` + "`globals.sql`" + `), and restore each database dump:
   ` + "```bash" + `
   psql -h 127.0.0.1 -U postgres -f db/latest/globals.sql
   pg_restore --clean --if-exists --no-owner -h 127.0.0.1 -U postgres -d persona db/latest/persona.dump
   ` + "```" + `
   Repeat ` + "`pg_restore`" + ` for any companion database dumps (such as ` + "`persona_manager.dump`" + `).
5. Start ` + "`personad`" + ` and verify hub health via ` + "`personad hub doctor`" + `.
`
	return os.WriteFile(path, []byte(doc), 0o600)
}

func buildSSHTransport(sshBin string) string {
	bin := sshBin
	if bin == "" || strings.ContainsAny(bin, " \t'\"") {
		bin = "ssh"
	}
	return strings.Join(append([]string{bin}, sshBatchArgs...), " ")
}

func roundTenth(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return float64(int64(v*10+0.5)) / 10
}

func nonEmptyStr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
