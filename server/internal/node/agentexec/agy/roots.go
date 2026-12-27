package agy

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Multi-account Antigravity data-directory discovery bounds (#17097).
const (
	RootsRescan      = 30 * time.Second
	RootsMaxProcs    = 64
	RootsScanTimeout = 5 * time.Second
)

// RootFromEnvBytes extracts ANTIGRAVITY_CLI_CONFIG_DIR or HOME/.gemini/antigravity-cli
// from a raw process environment buffer (/proc/<pid>/environ, kern.procargs2, or ps -E output).
func RootFromEnvBytes(env []byte) string {
	if len(env) == 0 {
		return ""
	}
	var cfgDir, home string
	if bytes.IndexByte(env, 0) >= 0 {
		for _, entry := range bytes.Split(env, []byte{0}) {
			k, v, ok := bytes.Cut(entry, []byte{'='})
			if !ok {
				continue
			}
			val := string(v)
			if strings.TrimSpace(val) == "" {
				continue
			}
			switch string(k) {
			case "ANTIGRAVITY_CLI_CONFIG_DIR":
				if cfgDir == "" {
					cfgDir = val
				}
			case "HOME":
				if home == "" {
					home = val
				}
			}
		}
	} else {
		s := string(env)
		cfgDir = psEnvValue(s, "ANTIGRAVITY_CLI_CONFIG_DIR")
		if cfgDir == "" {
			home = psEnvValue(s, "HOME")
		}
	}
	if cfgDir != "" {
		return cfgDir
	}
	if home != "" {
		return filepath.Join(home, ".gemini", "antigravity-cli")
	}
	return ""
}

func psEnvValue(s, key string) string {
	prefix := key + "="
	for off := 0; off < len(s); {
		rel := strings.Index(s[off:], prefix)
		if rel < 0 {
			return ""
		}
		idx := off + rel
		if idx > 0 {
			prev := s[idx-1]
			if prev != ' ' && prev != '\n' && prev != '\r' && prev != '\t' {
				off = idx + len(prefix)
				continue
			}
		}
		valStart := idx + len(prefix)
		end := valStart
		for end < len(s) {
			if s[end] == '\n' || s[end] == '\r' {
				break
			}
			if (s[end] == ' ' || s[end] == '\t') && startsEnvAssign(s[end+1:]) {
				break
			}
			end++
		}
		val := strings.TrimRight(s[valStart:end], " \t")
		if strings.TrimSpace(val) != "" {
			return val
		}
		off = end
	}
	return ""
}

func startsEnvAssign(s string) bool {
	if len(s) < 2 {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z') || c0 == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '=' {
			return true
		}
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return false
}

// CleanRootDir returns a cleaned absolute directory path, or "" if invalid.
func CleanRootDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return ""
	}
	return dir
}

// HasBrainDir reports whether root has a real brain subdirectory.
func HasBrainDir(root string) bool {
	if root == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(root, "brain"))
	return err == nil && st.IsDir()
}

// HasConversation reports whether root/brain/conversation exists as a real directory (not a symlink).
func HasConversation(root, conversation string) bool {
	if root == "" || conversation == "" {
		return false
	}
	st, err := os.Lstat(filepath.Join(root, "brain", conversation))
	return err == nil && st.IsDir()
}

// KnownConversationRoot checks extra[start:] under mu for the first root holding conversation.
func KnownConversationRoot(mu *sync.Mutex, extra *[]string, conversation string, start int) (string, int) {
	mu.Lock()
	total := len(*extra)
	var roots []string
	if total > start {
		roots = slices.Clone((*extra)[start:])
	}
	mu.Unlock()
	for _, root := range roots {
		if HasConversation(root, conversation) {
			return root, total
		}
	}
	return "", total
}

// RememberRoot records dir in extra under mu if it is a clean non-default root with a brain directory.
func RememberRoot(mu *sync.Mutex, extra *[]string, def, dir string) {
	dir = CleanRootDir(dir)
	if dir == "" || dir == filepath.Clean(def) || !HasBrainDir(dir) {
		return
	}
	mu.Lock()
	if !slices.Contains(*extra, dir) {
		*extra = append(*extra, dir)
	}
	mu.Unlock()
}

// ReportedPane pairs a pane ID with one conversation reported for it.
type ReportedPane struct {
	pane         string
	conversation string
}

// NewReportedPane constructs a ReportedPane entry.
func NewReportedPane(pane, conversation string) ReportedPane {
	return ReportedPane{pane: pane, conversation: conversation}
}

// RootScanGate throttles and coalesces multi-account data-directory scans
// across panes and runtime PIDs. Callers pass their own lock and extra slice.
type RootScanGate struct {
	scanned  map[string]time.Time
	scanning map[string]chan struct{}
}

func (g *RootScanGate) recordScanLocked(key string, at time.Time, rescan time.Duration) {
	if g.scanned == nil {
		g.scanned = map[string]time.Time{}
	} else if len(g.scanned) >= 64 {
		maps.DeleteFunc(g.scanned, func(_ string, t time.Time) bool {
			elapsed := at.Sub(t)
			return elapsed < 0 || elapsed >= rescan
		})
		if len(g.scanned) >= 64 {
			var oldestKey string
			var oldestAt time.Time
			for k, t := range g.scanned {
				if oldestKey == "" || t.Before(oldestAt) {
					oldestKey, oldestAt = k, t
				}
			}
			delete(g.scanned, oldestKey)
		}
	}
	g.scanned[key] = at
}

// ScanPID probes pid's process environment at most once per rescan interval and remembers any valid root.
func (g *RootScanGate) ScanPID(mu *sync.Mutex, extra *[]string, def string, pid int, now func() time.Time, rescan time.Duration, rootOfPID func(int) string) {
	if pid <= 0 {
		return
	}
	key := fmt.Sprintf("runtime-pid:%d", pid)
	at := now()
	mu.Lock()
	if last, seen := g.scanned[key]; seen {
		if elapsed := at.Sub(last); elapsed >= 0 && elapsed < rescan {
			mu.Unlock()
			return
		}
	}
	g.recordScanLocked(key, at, rescan)
	mu.Unlock()
	if root := CleanRootDir(rootOfPID(pid)); root != "" && root != filepath.Clean(def) && HasBrainDir(root) {
		mu.Lock()
		if !slices.Contains(*extra, root) {
			*extra = append(*extra, root)
		}
		mu.Unlock()
	}
}

// ScanPane coalesces concurrent scans for pane and throttles rescans to once per rescan duration.
func (g *RootScanGate) ScanPane(
	ctx context.Context,
	mu *sync.Mutex,
	extra *[]string,
	def, pane string,
	now func() time.Time,
	rescan time.Duration,
	readPane func(context.Context, string) []string,
) bool {
	if pane == "" || ctx.Err() != nil {
		return false
	}
	at := now()
	mu.Lock()
	if inFlight, ok := g.scanning[pane]; ok {
		mu.Unlock()
		select {
		case <-inFlight:
			return true
		case <-ctx.Done():
			return false
		}
	}
	if last, ok := g.scanned[pane]; ok {
		if elapsed := at.Sub(last); elapsed >= 0 && elapsed < rescan {
			mu.Unlock()
			return false
		}
	}
	if g.scanning == nil {
		g.scanning = map[string]chan struct{}{}
	}
	done := make(chan struct{})
	g.scanning[pane] = done
	known := slices.Clone(*extra)
	mu.Unlock()

	var found []string
	completed := false
	defer func() {
		end := now()
		mu.Lock()
		for _, root := range found {
			if !slices.Contains(*extra, root) {
				*extra = append(*extra, root)
			}
		}
		if completed {
			g.recordScanLocked(pane, end, rescan)
		}
		delete(g.scanning, pane)
		mu.Unlock()
		close(done)
	}()

	def = filepath.Clean(def)
	for _, root := range readPane(ctx, pane) {
		root = CleanRootDir(root)
		if root == "" || root == def || slices.Contains(known, root) || slices.Contains(found, root) || !HasBrainDir(root) {
			continue
		}
		found = append(found, root)
	}
	completed = ctx.Err() == nil
	return len(found) > 0
}

// ResolveKnownRoot resolves conversation from def or already-remembered extra roots without scanning.
func ResolveKnownRoot(def, conversation string, validID func(string) bool, mu *sync.Mutex, extra *[]string) string {
	if (validID != nil && !validID(conversation)) || HasConversation(def, conversation) {
		return def
	}
	root, _ := KnownConversationRoot(mu, extra, conversation, 0)
	return cmp.Or(root, def)
}

// ResolveRoot locates conversation's data root across def, remembered roots,
// candidate dirs, runtime PIDs, and live panes, falling back to def.
func ResolveRoot(
	def, conversation string,
	validID func(string) bool,
	mu *sync.Mutex,
	extra *[]string,
	candidates func() []string,
	scanRuntimes func(),
	scanPanes func() bool,
) string {
	if (validID != nil && !validID(conversation)) || HasConversation(def, conversation) {
		return def
	}
	root, knownLen := KnownConversationRoot(mu, extra, conversation, 0)
	if root != "" {
		return root
	}
	if candidates != nil {
		for _, dir := range candidates() {
			if HasConversation(dir, conversation) {
				RememberRoot(mu, extra, def, dir)
				return dir
			}
		}
	}
	if scanRuntimes != nil {
		scanRuntimes()
	}
	if scanPanes != nil {
		scanPanes()
	}
	if root, _ := KnownConversationRoot(mu, extra, conversation, knownLen); root != "" {
		return root
	}
	return def
}

// ScanReportedPanes scans only panes whose reported conversation is not yet
// found under def or any already-known extra root.
func ScanReportedPanes(
	ctx context.Context,
	def string,
	reported []ReportedPane,
	mu *sync.Mutex,
	extra *[]string,
	scanPane func(context.Context, string) bool,
) bool {
	if len(reported) == 0 || scanPane == nil {
		return false
	}
	mu.Lock()
	known := slices.Clone(*extra)
	mu.Unlock()
	var panes []ReportedPane
	seenPane := make(map[string]bool, len(reported))
	for _, r := range reported {
		if seenPane[r.pane] || HasConversation(def, r.conversation) ||
			slices.ContainsFunc(known, func(root string) bool { return HasConversation(root, r.conversation) }) {
			continue
		}
		seenPane[r.pane] = true
		panes = append(panes, r)
	}
	if len(panes) == 0 {
		return false
	}
	scanned := false
	for _, p := range panes {
		if ctx.Err() != nil {
			break
		}
		if r, _ := KnownConversationRoot(mu, extra, p.conversation, len(known)); r != "" {
			continue
		}
		if scanPane(ctx, p.pane) {
			scanned = true
		}
	}
	return scanned
}
