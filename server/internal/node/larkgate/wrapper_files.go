package larkgate

import (
	"os"
	"path/filepath"
	"strings"
)

// RemoveStaleWrappers takes out of bin the gate commands Persona wrote there that kept does not name.
func RemoveStaleWrappers(bin string, kept map[string]bool) {
	// A gate gone (the plugin switched off, the skill removed): its command goes too.
	if ents, err := os.ReadDir(bin); err == nil {
		for _, e := range ents {
			if kept[e.Name()] {
				continue
			}
			p := filepath.Join(bin, e.Name())
			if e.Name() == "lark-cli" {
				if e.Type().IsRegular() {
					RemoveLegacyLarkCLIWrapper(p)
				}
				continue
			}
			if b, err := os.ReadFile(p); err == nil && (strings.Contains(string(b), GateWrapperMark) || strings.Contains(string(b), LegacyWrapperMark)) {
				_ = os.Remove(p)
			}
		}
	}
}

// ValidEnvName reports whether s matches ^[A-Z_][A-Z0-9_]*$.
func ValidEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c == '_' {
			continue
		}
		if i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}
