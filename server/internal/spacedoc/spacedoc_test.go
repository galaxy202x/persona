package spacedoc_test

import (
	"strings"
	"testing"

	a "github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

func TestSpaceDocument(t *testing.T) {
	b, e := "<!-- persona:managed:state:begin -->", "<!-- persona:managed:state:end -->"
	old := "notes" + b + "\nold\n" + e + "after"
	if got := a.MergeHumanAndState(old, b+"\nnew\n"+e); got.Refused != "" || got.Content != "notes"+b+"\nnew\n"+e+"after" {
		t.Fatal(got)
	}
	if a.Managed(old) == a.Managed(b+"old"+e) || a.Managed(old) != a.Managed("more"+old) {
		t.Fatal("raw bytes")
	}
	x := strings.ReplaceAll(old, ":state:", ":other:")
	if a.Managed(old+x) == a.Managed(x+old) || a.Managed(old) == a.Managed(old+b) {
		t.Fatal("block order")
	}
	for _, s := range []string{"", old + old, e + b} {
		if why := a.ApplyStateUpdate(s, "x").Refused; why != "no_state_block" {
			t.Fatal(why)
		}
	}
	if why := a.ApplyStateUpdate(old, strings.Repeat("x", 2049)).Refused; why != "too_large" {
		t.Fatal(why)
	}
	if !a.Read(strings.Repeat("x", 65536)).Valid || a.Read(strings.Repeat("x", 65537)).Valid || a.Read("\xff").Valid {
		t.Fatal("invalid length or encoding")
	}
}

func TestSpaceDocumentCRLFAndMalformedMerge(t *testing.T) {
	b, e := "<!-- persona:managed:state:begin -->", "<!-- persona:managed:state:end -->"
	orig := "notes\r\n" + b + "\r\nold\r\n" + e + "\r\nafter"
	latestCRLF := "other\r\n" + b + "\r\nline1\r\nline2\r\n" + e + "\r\ntail"

	// ParseStateBlock must strip CRLF framing cleanly without leaving stray \r\n or \r.
	if got := a.Read(latestCRLF).State; got != "line1\r\nline2" {
		t.Fatalf("Read(latestCRLF).State = %q, want %q", got, "line1\r\nline2")
	}
	if got := a.Read(b + "\r\n" + e).State; got != "" {
		t.Fatalf("Read(empty CRLF block).State = %q, want empty", got)
	}
	// Preserve an intentional blank line inside CRLF framing.
	if got := a.Read(b + "\r\n\r\nindented\r\n" + e).State; got != "\r\nindented" {
		t.Fatalf("Read(leading blank line CRLF).State = %q, want %q", got, "\r\nindented")
	}

	// MergeHumanAndState on CRLF documents must not prepend a stray \r\n.
	merged := a.MergeHumanAndState(orig, latestCRLF)
	if merged.Refused != "" {
		t.Fatalf("MergeHumanAndState refused: %s", merged.Refused)
	}
	want := "notes\r\n" + b + "\nline1\r\nline2\n" + e + "\r\nafter"
	if merged.Content != want {
		t.Fatalf("MergeHumanAndState(CRLF) = %q, want %q", merged.Content, want)
	}
	// Repeated merge must be idempotent.
	merged2 := a.MergeHumanAndState(merged.Content, latestCRLF)
	if merged2.Refused != "" || merged2.Content != want {
		t.Fatalf("repeated MergeHumanAndState = (%q, refused=%q), want %q", merged2.Content, merged2.Refused, want)
	}

	// Empty CRLF latest state must cleanly clear the state block without leaving stray \r.
	cleared := a.MergeHumanAndState(orig, "x\r\n"+b+"\r\n"+e)
	if cleared.Refused != "" || cleared.Content != "notes\r\n"+b+"\n"+e+"\r\nafter" {
		t.Fatalf("empty CRLF merge = %+v", cleared)
	}

	// MergeHumanAndState must refuse when latest lacks a single valid delimited state block
	// rather than silently wiping original's state block.
	for _, bad := range []string{"", "no markers", orig + orig, e + "\nstate\n" + b} {
		if got := a.MergeHumanAndState(orig, bad); got.Refused != "no_state_block" {
			t.Fatalf("MergeHumanAndState(orig, %q) = %+v, want Refused=no_state_block", bad, got)
		}
	}
}
