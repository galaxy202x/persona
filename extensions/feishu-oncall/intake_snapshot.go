package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The history cursor has already advanced when Main dispatches the trigger.
// Keep just the rendered lines, image references and cursor fields.
type triggerScope struct{ chat, thread, message string }
type triggerSnapshot struct {
	triggeredAt  int64
	stale        bool
	collected    time.Time
	lines, paths []string
	items        []feishuBotMessageItem
	refs         []feishuImageRef
	files        map[string]string
}

// A human can add evidence after the mention without addressing the bot.
// Refresh just that chat/topic on dispatch, retaining the earlier evidence.
func (b *feishuBot) markSupplement(in triggerScope) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for scope, s := range b.snapshots {
		if scope.chat == in.chat && scope.thread == in.thread && scope.message != in.message {
			s.stale = true
			b.snapshots[scope] = s
		}
	}
}

func (scope triggerScope) segment() string {
	return fmt.Sprintf("trigger_%x", sha256.Sum256([]byte(fmt.Sprintf("%q:%q:%q", scope.chat, scope.thread, scope.message))))
}

func (b *feishuBot) collectSnapshot(ctx context.Context, scope triggerScope, trigger feishuBotMessageItem, req *oncallDispatchReq) triggerSnapshot {
	seg := scope.segment()
	unlock := b.store.lockIntake(ctx, "snapshot:"+seg, true)
	if unlock == nil {
		return triggerSnapshot{}
	}
	defer unlock()
	now := b.now()
	b.mu.Lock()
	cached, hit := b.snapshots[scope]
	b.mu.Unlock()
	if !hit {
		cached.collected = now
		// Accept only the Feishu envelope timestamp. Never infer an event
		// time from an MCP argument, a chat line, or the dispatch time.
		if req == nil {
			if ms, err := strconv.ParseInt(trigger.CreateTime, 10, 64); err == nil && ms >= 1_000_000_000_000 && ms <= now.UnixMilli() {
				cached.triggeredAt = ms
			}
		}
	} else if now.Sub(cached.collected) > 5*time.Minute {
		cached.stale = true
	}
	// nil items indicates an unavailable history API. An empty, successful
	// page is reusable too. A partial image failure only retries missing files.
	needHistory := req == nil || hit || scope.thread != "" || len(mergeUniqueStrings(1, req.RecentChatLines)) == 0
	if cached.stale || cached.items == nil && needHistory {
		lines, items := b.fetchRecentMessages(ctx, scope.chat, scope.thread, scope.message)
		if items != nil {
			cached.lines = mergeUniqueStrings(0, cached.lines, lines)
			cached.items = items
			cached.stale = false
			cached.collected = now
		}
	} else if req != nil {
		// The trigger already consumed this page. Reuse the evidence but
		// do not advance the lane's cursor twice.
		cached.items = nil
	}
	refs := extractBotImageRefs(cached.items, &trigger, maxImagesPerTrigger)
	refs = append(cached.refs[:len(cached.refs):len(cached.refs)], refs...)
	cached.refs = nil
	var supplied []string
	if req != nil {
		supplied = b.scopedAttachmentPaths(scope, *req)
		cached.lines = mergeUniqueStrings(0, cached.lines, req.RecentChatLines)
	}
	if cached.items != nil {
		clean := make([]feishuBotMessageItem, len(cached.items))
		for i, m := range cached.items {
			clean[i] = feishuBotMessageItem{MessageID: m.MessageID, CreateTime: m.CreateTime}
		}
		cached.items = clean
	}
	saved := make(map[string]string)
	for _, p := range supplied {
		name := filepath.Base(p)
		saved[strings.TrimSuffix(name, filepath.Ext(name))] = p
	}
	seen := map[string]bool{}
	var missing []feishuImageRef
	for _, ref := range refs {
		if seen[ref.FileKey] || len(cached.refs) == maxImagesPerTrigger {
			continue
		}
		seen[ref.FileKey] = true
		cached.refs = append(cached.refs, ref)
		if path := cached.files[ref.FileKey]; path != "" && len(b.filterValidAttachmentPaths([]string{path})) > 0 {
			saved[ref.FileKey] = path
		}
		if saved[ref.FileKey] == "" && len(missing)+len(supplied) < maxImagesPerTrigger {
			missing = append(missing, ref)
		}
	}
	for key, path := range b.downloadImagesByKey(ctx, seg, missing) {
		saved[key] = path
	}
	cached.files = saved
	cached.paths = nil
	for _, ref := range cached.refs {
		if path := saved[ref.FileKey]; path != "" {
			cached.paths = append(cached.paths, path)
		}
	}
	cached.paths = mergeUniqueStrings(maxImagesPerTrigger, supplied, cached.paths)
	if scope.message != "" && req == nil {
		b.mu.Lock()
		if b.snapshots == nil {
			b.snapshots = make(map[triggerScope]triggerSnapshot)
		}
		if len(b.snapshots) >= 128 {
			var oldest triggerScope
			var first time.Time
			for k, v := range b.snapshots {
				if first.IsZero() || v.collected.Before(first) {
					first = v.collected
					oldest = k
				}
			}
			delete(b.snapshots, oldest)
		}
		b.snapshots[scope] = cached
		b.mu.Unlock()
	}
	return cached
}

func (b *feishuBot) scopedAttachmentPaths(scope triggerScope, req oncallDispatchReq) []string {
	allowed := map[string]bool{}
	if scope.message != "" {
		allowed[scope.segment()] = true
	} else if scope.thread == "" && req.TriggerType == "bot_added" {
		minute := b.now().Unix() / 60
		for offset := int64(0); offset < 6; offset++ {
			allowed[buildTriggerAttachmentDirSeg(scope.chat, fmt.Sprintf("bot_added_%d", minute-offset))] = true
		}
	}
	root, err := filepath.Abs(b.cfg.AttachmentsDir())
	if err != nil {
		return nil
	}
	var scoped []string
	for _, p := range req.AttachmentPaths {
		rel, err := filepath.Rel(root, strings.TrimSpace(p))
		if err != nil {
			continue
		}
		dir, _, ok := strings.Cut(rel, string(filepath.Separator))
		if ok && allowed[dir] {
			scoped = append(scoped, p)
		}
	}
	return b.filterValidAttachmentPaths(scoped)
}

// Check all existing components, including the attachment root itself,
// before either creating a directory or returning a path to a worker.
func noAttachmentSymlinks(path string) bool {
	for {
		info, err := os.Lstat(path)
		if err != nil && !os.IsNotExist(err) || err == nil && info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return true
		}
		path = parent
	}
}

// Check the configured attachment root and every component below it. System
// ancestors above the root (for example /var on macOS) may be symlinks.
func noAttachmentSymlinksWithin(root, path string) bool {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if st, err := os.Lstat(rootAbs); err == nil {
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			return false
		}
	} else if !os.IsNotExist(err) {
		return false
	}
	if rel == "." {
		return true
	}
	cur := rootAbs
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return true
			}
			return false
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if i < len(parts)-1 && !st.IsDir() {
			return false
		}
	}
	return true
}
