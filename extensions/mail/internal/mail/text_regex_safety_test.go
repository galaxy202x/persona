package mail

import "testing"

// TestRegexSafetyPrecompiledPatterns covers the package-level, statically
// precompiled text regexps and the reference trimming that uses them.
func TestRegexSafetyPrecompiledPatterns(t *testing.T) {
	if !splitReference.MatchString("&amp") || splitReference.MatchString("hello") {
		t.Fatalf("splitReference match behavior changed: %q", splitReference.String())
	}
	if got := dropSplitReference("hello &amp"); got != "hello " {
		t.Fatalf("dropSplitReference = %q, want %q", got, "hello ")
	}
	if got := dropSplitReference("hello"); got != "hello" {
		t.Fatalf("dropSplitReference changed text without an ampersand: %q", got)
	}
	if !partStart.MatchString("--boundary\r\nContent-Type: text/plain:") {
		t.Fatalf("partStart failed to match a part header: %q", partStart.String())
	}
	if got := ReadableText("<p>one</p><p>two</p><ul><li>a</li><li>b</li></ul>"); got == "" {
		t.Fatal("ReadableText returned empty for a simple HTML mail")
	}
}
