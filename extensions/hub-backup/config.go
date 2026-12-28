//persona:layer library
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	defaultPersonaHome     = "~/.persona"
	defaultBackupDir       = "~/backups/persona-hub"
	defaultRemoteDir       = "backups/persona-hub"
	defaultKeepDailyDB     = 14
	defaultKeepWeeklyDB    = 4
	defaultKeepDailyFiles  = 14
	minKeepDaily           = 1
	maxKeepDaily           = 365
	maxKeepWeekly          = 52
	defaultStatusFile      = "~/.local/state/persona-backup/status.json"
	defaultSystemdUnit     = "persona-backup.service"
	defaultStaleAfterHours = 36
	minStaleAfterHours     = 1
	maxStaleAfterHours     = 720
	defaultLogTailLines    = 15
	maxLogTailLines        = 50
	maxTriageRulesRunes    = 4000
)

var (
	systemdUnitPattern   = regexp.MustCompile(`^[A-Za-z0-9@._-]{1,128}\.service$`)
	dbNamePattern        = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,62}$`)
	remoteHostPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,127}$`)
	remoteSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// ExecutionMode is the closed sum type selecting how hub-backup executes backups.
type ExecutionMode string

const (
	ModeBuiltin  ExecutionMode = "builtin"
	ModeExternal ExecutionMode = "external"
)

// ParseExecutionMode validates execution_mode at the configuration boundary.
func ParseExecutionMode(raw string) (ExecutionMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(ModeBuiltin):
		return ModeBuiltin, nil
	case string(ModeExternal):
		return ModeExternal, nil
	default:
		return "", fmt.Errorf("invalid execution_mode %q: expected %q or %q", raw, ModeBuiltin, ModeExternal)
	}
}

// SystemdUnit is a validated systemd user service unit name. The zero value means
// external systemd triggering is disabled.
type SystemdUnit struct {
	name string
}

// ParseSystemdUnit validates a systemd .service unit name at the configuration boundary.
func ParseSystemdUnit(raw string) (SystemdUnit, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return SystemdUnit{}, nil
	}
	if !systemdUnitPattern.MatchString(trimmed) {
		return SystemdUnit{}, fmt.Errorf("invalid systemd unit name %q: expected <name>.service", trimmed)
	}
	return SystemdUnit{name: trimmed}, nil
}

// Enabled reports whether a systemd unit is configured for on-demand backup triggers.
func (u SystemdUnit) Enabled() bool { return u.name != "" }

// String returns the validated unit name, or empty when disabled.
func (u SystemdUnit) String() string { return u.name }

// DBName is a validated PostgreSQL database name.
type DBName struct {
	name string
}

// ParseDBName validates one PostgreSQL database identifier at the configuration boundary.
func ParseDBName(raw string) (DBName, error) {
	trimmed := strings.TrimSpace(raw)
	if !dbNamePattern.MatchString(trimmed) {
		return DBName{}, fmt.Errorf("invalid database name %q", trimmed)
	}
	return DBName{name: trimmed}, nil
}

// String returns the validated database name.
func (d DBName) String() string { return d.name }

// ParseDatabaseList parses a comma-separated list of PostgreSQL database names.
func ParseDatabaseList(raw string) ([]DBName, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]DBName, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		db, err := ParseDBName(part)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[db.name]; dup {
			continue
		}
		seen[db.name] = struct{}{}
		out = append(out, db)
	}
	return out, nil
}

// RemoteTarget is a validated SSH host + relative destination directory pair.
// Its zero value means off-site replication is disabled.
type RemoteTarget struct {
	host string
	dir  string
}

// ParseRemoteTarget validates remote_host and remote_dir once at the boundary so
// shell/rsync option injection and path traversal cannot be represented internally.
func ParseRemoteTarget(rawHost, rawDir string) (RemoteTarget, error) {
	host := strings.TrimSpace(rawHost)
	if host == "" {
		return RemoteTarget{}, nil
	}
	if !remoteHostPattern.MatchString(host) {
		return RemoteTarget{}, fmt.Errorf("invalid remote_host %q: must start with alphanumeric and contain only [A-Za-z0-9@._-]", host)
	}
	dir := strings.TrimSpace(rawDir)
	if dir == "" {
		dir = defaultRemoteDir
	}
	dir = strings.TrimPrefix(dir, "~/")
	if strings.HasPrefix(dir, "/") || strings.HasSuffix(dir, "/") || strings.Contains(dir, "\\") {
		return RemoteTarget{}, fmt.Errorf("invalid remote_dir %q: must be a clean relative path under remote home", rawDir)
	}
	segs := strings.Split(dir, "/")
	if len(segs) == 0 || len(segs) > 12 {
		return RemoteTarget{}, fmt.Errorf("invalid remote_dir %q: invalid path depth", rawDir)
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || !remoteSegmentPattern.MatchString(seg) {
			return RemoteTarget{}, fmt.Errorf("invalid remote_dir %q: invalid segment %q", rawDir, seg)
		}
	}
	return RemoteTarget{host: host, dir: strings.Join(segs, "/")}, nil
}

// Enabled reports whether off-site SSH replication is configured.
func (r RemoteTarget) Enabled() bool { return r.host != "" && r.dir != "" }

// Host returns the validated SSH host or alias.
func (r RemoteTarget) Host() string { return r.host }

// Dir returns the validated relative directory path under the remote user's home.
func (r RemoteTarget) Dir() string { return r.dir }

// Display returns a concise human-readable target summary.
func (r RemoteTarget) Display() string {
	if !r.Enabled() {
		return ""
	}
	return r.host + ":~/" + r.dir
}

// BuiltinConfig holds validated settings for built-in backup execution.
type BuiltinConfig struct {
	PersonaHome    string
	BackupDir      string
	Databases      []DBName
	PgBinDir       string
	Remote         RemoteTarget
	KeepDailyDB    int
	KeepWeeklyDB   int
	KeepDailyFiles int
}

// Config is the validated runtime configuration parsed once at initialize.
type Config struct {
	Mode            ExecutionMode
	Builtin         BuiltinConfig
	StatusFile      string
	LogFile         string
	SystemdUnit     SystemdUnit
	StaleAfterHours int
	LogTailLines    int
	AlertOnDegraded bool
	TriageRules     string
}

type rawConfig struct {
	ExecutionMode   *string `json:"execution_mode"`
	PersonaHome     *string `json:"persona_home"`
	BackupDir       *string `json:"backup_dir"`
	Databases       *string `json:"databases"`
	PgBinDir        *string `json:"pg_bin_dir"`
	RemoteHost      *string `json:"remote_host"`
	RemoteDir       *string `json:"remote_dir"`
	KeepDailyDB     *int    `json:"keep_daily_db"`
	KeepWeeklyDB    *int    `json:"keep_weekly_db"`
	KeepDailyFiles  *int    `json:"keep_daily_files"`
	StatusFile      *string `json:"status_file"`
	LogFile         *string `json:"log_file"`
	SystemdUnit     *string `json:"systemd_unit"`
	StaleAfterHours *int    `json:"stale_after_hours"`
	LogTailLines    *int    `json:"log_tail_lines"`
	AlertOnDegraded *bool   `json:"alert_on_degraded"`
	TriageRules     *string `json:"triage_rules"`
}

// ParseConfig parses and normalizes extension configuration once at the protocol boundary.
func ParseConfig(raw json.RawMessage, homeDir string) (Config, error) {
	var in rawConfig
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return Config{}, fmt.Errorf("decode hub-backup config: %w", err)
		}
	}

	modeRaw := string(ModeBuiltin)
	if in.ExecutionMode != nil {
		modeRaw = *in.ExecutionMode
	}
	mode, err := ParseExecutionMode(modeRaw)
	if err != nil {
		return Config{}, fmt.Errorf("execution_mode: %w", err)
	}

	staleHours := clampInt(in.StaleAfterHours, defaultStaleAfterHours, minStaleAfterHours, maxStaleAfterHours)
	tailLines := clampInt(in.LogTailLines, defaultLogTailLines, 0, maxLogTailLines)

	alertDegraded := true
	if in.AlertOnDegraded != nil {
		alertDegraded = *in.AlertOnDegraded
	}

	triageRules := ""
	if in.TriageRules != nil {
		triageRules = truncateRunes(strings.TrimSpace(*in.TriageRules), maxTriageRulesRunes)
	}

	cfg := Config{
		Mode:            mode,
		StaleAfterHours: staleHours,
		LogTailLines:    tailLines,
		AlertOnDegraded: alertDegraded,
		TriageRules:     triageRules,
	}

	switch mode {
	case ModeBuiltin:
		personaRaw := defaultPersonaHome
		if in.PersonaHome != nil && strings.TrimSpace(*in.PersonaHome) != "" {
			personaRaw = *in.PersonaHome
		}
		personaHome, err := expandPath(personaRaw, homeDir)
		if err != nil {
			return Config{}, fmt.Errorf("persona_home: %w", err)
		}

		backupRaw := defaultBackupDir
		if in.BackupDir != nil && strings.TrimSpace(*in.BackupDir) != "" {
			backupRaw = *in.BackupDir
		}
		backupDir, err := expandPath(backupRaw, homeDir)
		if err != nil {
			return Config{}, fmt.Errorf("backup_dir: %w", err)
		}
		if err := ensureDisjointDirs(personaHome, backupDir); err != nil {
			return Config{}, err
		}

		var dbs []DBName
		if in.Databases != nil {
			dbs, err = ParseDatabaseList(*in.Databases)
			if err != nil {
				return Config{}, fmt.Errorf("databases: %w", err)
			}
		}

		pgBinDir := ""
		if in.PgBinDir != nil && strings.TrimSpace(*in.PgBinDir) != "" {
			pgBinDir, err = expandPath(*in.PgBinDir, homeDir)
			if err != nil {
				return Config{}, fmt.Errorf("pg_bin_dir: %w", err)
			}
		}

		remoteHost := ""
		if in.RemoteHost != nil {
			remoteHost = *in.RemoteHost
		}
		remoteDir := defaultRemoteDir
		if in.RemoteDir != nil {
			remoteDir = *in.RemoteDir
		}
		remote, err := ParseRemoteTarget(remoteHost, remoteDir)
		if err != nil {
			return Config{}, err
		}

		cfg.Builtin = BuiltinConfig{
			PersonaHome:    personaHome,
			BackupDir:      backupDir,
			Databases:      dbs,
			PgBinDir:       pgBinDir,
			Remote:         remote,
			KeepDailyDB:    clampInt(in.KeepDailyDB, defaultKeepDailyDB, minKeepDaily, maxKeepDaily),
			KeepWeeklyDB:   clampInt(in.KeepWeeklyDB, defaultKeepWeeklyDB, 0, maxKeepWeekly),
			KeepDailyFiles: clampInt(in.KeepDailyFiles, defaultKeepDailyFiles, minKeepDaily, maxKeepDaily),
		}
		cfg.StatusFile = filepath.Join(backupDir, "status.json")
		cfg.LogFile = filepath.Join(backupDir, "backup.log")

	case ModeExternal:
		statusRaw := defaultStatusFile
		if in.StatusFile != nil {
			statusRaw = strings.TrimSpace(*in.StatusFile)
		}
		statusPath, err := expandPath(statusRaw, homeDir)
		if err != nil {
			return Config{}, fmt.Errorf("status_file: %w", err)
		}

		logPath := ""
		if in.LogFile != nil && strings.TrimSpace(*in.LogFile) != "" {
			logPath, err = expandPath(strings.TrimSpace(*in.LogFile), homeDir)
			if err != nil {
				return Config{}, fmt.Errorf("log_file: %w", err)
			}
		}

		unitRaw := defaultSystemdUnit
		if in.SystemdUnit != nil {
			unitRaw = *in.SystemdUnit
		}
		unit, err := ParseSystemdUnit(unitRaw)
		if err != nil {
			return Config{}, fmt.Errorf("systemd_unit: %w", err)
		}

		cfg.StatusFile = statusPath
		cfg.LogFile = logPath
		cfg.SystemdUnit = unit
	}

	return cfg, nil
}

func clampInt(in *int, def, lo, hi int) int {
	v := def
	if in != nil {
		v = *in
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func ensureDisjointDirs(personaHome, backupDir string) error {
	if personaHome == "" || backupDir == "" {
		return errors.New("persona_home and backup_dir must both be non-empty")
	}
	pClean, err := filepath.Abs(personaHome)
	if err != nil {
		return fmt.Errorf("resolve persona_home: %w", err)
	}
	bClean, err := filepath.Abs(backupDir)
	if err != nil {
		return fmt.Errorf("resolve backup_dir: %w", err)
	}
	if pClean == bClean {
		return errors.New("backup_dir must not equal persona_home")
	}
	if isSubPath(pClean, bClean) {
		return errors.New("backup_dir must not be inside persona_home")
	}
	if isSubPath(bClean, pClean) {
		return errors.New("persona_home must not be inside backup_dir")
	}
	return nil
}

func isSubPath(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func expandPath(p, homeDir string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("path contains NUL byte")
	}
	if strings.HasPrefix(p, "-") {
		return "", errors.New("path must not start with '-'")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if strings.TrimSpace(homeDir) == "" {
			return "", errors.New("cannot expand ~ without home directory")
		}
		if p == "~" {
			return filepath.Clean(homeDir), nil
		}
		return filepath.Clean(filepath.Join(homeDir, p[2:])), nil
	}
	return filepath.Clean(p), nil
}
