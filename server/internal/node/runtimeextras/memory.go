package runtimeextras

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

// ApplyRuntimeMemory sets the per-turn directory and returns the directory whose index
// still belongs in the first snapshot. Only local runtimes with standing memory consume
// an explicit empty directory as revocation.
func ApplyRuntimeMemory(turn map[string]any, dir string, standing bool) string {
	if dir != "" || standing {
		turn["memory_dir"] = dir
	}
	if !standing {
		return dir
	}
	if dir != "" {
		turn["memory_instructions"] = prompts.RenderRuntimeInstructions(prompts.RuntimeInstructions{Dir: dir, Standing: true})
	}
	return ""
}

// CopyStartMemory prepares the system layer before the runtime opens the session.
// Legacy runtimes only receive memory_dir on send.
func CopyStartMemory(start, turn map[string]any) {
	if instructions, ok := turn["memory_instructions"]; ok {
		start["memory_dir"] = turn["memory_dir"]
		start["memory_instructions"] = instructions
	}
}

func clipUTF8Bytes(b []byte, limit int) []byte {
	if len(b) <= limit {
		return b
	}
	n := limit
	for n > 0 && limit-n < utf8.UTFMax && !utf8.RuneStart(b[n]) {
		n--
	}
	if n < limit {
		if r, size := utf8.DecodeRune(b[n:]); r == utf8.RuneError && size == 1 {
			return b[:limit]
		} else if n+size <= limit {
			return b[:n+size]
		}
	}
	return b[:n]
}

// FirstTurnInstructions preserves skill gates even when a local runtime owns the index.
func FirstTurnInstructions(r prompts.RuntimeInstructions) string {
	if r.Dir != "" {
		index, _ := os.ReadFile(filepath.Join(r.Dir, "MEMORY.md"))
		if len(index) > 24*1024 {
			r.Index, r.Truncated = strings.TrimLeftFunc(string(clipUTF8Bytes(index, 24*1024)), unicode.IsSpace), true
		} else {
			r.Index = strings.TrimSpace(string(index))
		}
	}
	return prompts.RenderRuntimeInstructions(r)
}
