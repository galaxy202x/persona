package mailwire

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestFolderKey(t *testing.T) {
	cases := []struct {
		name    string
		account string
		mailbox string
		want    string
	}{
		{name: "empty mailbox", account: "acc-1", mailbox: "", want: "acc-1"},
		{name: "uppercase INBOX", account: "acc-1", mailbox: "INBOX", want: "acc-1"},
		{name: "lowercase inbox", account: "acc-1", mailbox: "inbox", want: "acc-1"},
		{name: "mixed case InBoX", account: "acc-1", mailbox: "InBoX", want: "acc-1"},
		{
			name:    "non-inbox folder",
			account: "acc-1",
			mailbox: "Sent",
			want:    "acc-1:m:" + base64.RawURLEncoding.EncodeToString([]byte("Sent")),
		},
		{
			name:    "delimiter safe folder name",
			account: "acc-1",
			mailbox: "Work:m:/2026/归档",
			want:    "acc-1:m:" + base64.RawURLEncoding.EncodeToString([]byte("Work:m:/2026/归档")),
		},
		{
			name:    "empty account with custom mailbox",
			account: "",
			mailbox: "Archive",
			want:    ":m:" + base64.RawURLEncoding.EncodeToString([]byte("Archive")),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FolderKey(tc.account, tc.mailbox)
			if got != tc.want {
				t.Fatalf("FolderKey(%q, %q) = %q, want %q", tc.account, tc.mailbox, got, tc.want)
			}
			if tc.mailbox != "" && !strings.EqualFold(tc.mailbox, "INBOX") {
				suffix := strings.TrimPrefix(got, tc.account+":m:")
				decoded, err := base64.RawURLEncoding.DecodeString(suffix)
				if err != nil || string(decoded) != tc.mailbox {
					t.Fatalf("encoded folder suffix %q decoded to %q (%v), want %q", suffix, decoded, err, tc.mailbox)
				}
			}
		})
	}

	// Non-INBOX folder names remain case-sensitive.
	if FolderKey("acc-1", "Sent") == FolderKey("acc-1", "sent") {
		t.Fatal("non-INBOX folder keys must be case-sensitive")
	}
}

func TestStripSubjectPrefix(t *testing.T) {
	tag30 := "[" + strings.Repeat("a", 30) + "]"
	tag31 := "[" + strings.Repeat("a", 31) + "]"

	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "plain subject", in: "Weekly sync", want: "Weekly sync"},
		{name: "english Re", in: "Re: Weekly sync", want: "Weekly sync"},
		{name: "english lowercase fwd with spaces", in: "  fwd :  Weekly sync", want: "Weekly sync"},
		{name: "german AW", in: "AW: Status update", want: "Status update"},
		{name: "chinese reply fullwidth colon", in: "回复：项目进度", want: "项目进度"},
		{name: "chinese answer and forward", in: "转发: 答复：Re: 预算评审", want: "预算评审"},
		{name: "mailing list tag", in: "[eng-list] Release checklist", want: "Release checklist"},
		{name: "nested mixed prefixes", in: "  Re: [team] 转发： Fwd:  [ops] Incident #42", want: "Incident #42"},
		{name: "max length 30 tag stripped", in: tag30 + " Notes", want: "Notes"},
		{name: "over 30 char tag preserved", in: tag31 + " Notes", want: tag31 + " Notes"},
		{name: "empty brackets preserved", in: "[] Notes", want: "[] Notes"},
		{name: "inline Re preserved", in: "Action Re: budget", want: "Action Re: budget"},
		{name: "only prefix becomes empty", in: "Re: Fwd: ", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripSubjectPrefix(tc.in); got != tc.want {
				t.Fatalf("StripSubjectPrefix(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestThreadKey(t *testing.T) {
	// Replies, forwards, case differences, and extra whitespace map to the same thread key.
	base := ThreadKey("Project Update", "alice@example.com")
	if len(base) != 12 {
		t.Fatalf("ThreadKey length = %d, want 12 hex chars (%q)", len(base), base)
	}
	variants := []string{
		"Re: Project Update",
		"  RE: Fwd:   project   update  ",
		"回复： [team] PROJECT\tUPDATE",
	}
	for _, v := range variants {
		if got := ThreadKey(v, "bob@example.com"); got != base {
			t.Errorf("ThreadKey(%q, bob) = %q, want %q", v, got, base)
		}
	}

	// Subjectless messages group by normalized sender when known.
	senderKey := ThreadKey("", "  Alice@Example.COM ")
	if got := ThreadKey("Re: ", "alice@example.com"); got != senderKey {
		t.Fatalf("prefix-only subject should use sender fallback: got %q, want %q", got, senderKey)
	}
	if other := ThreadKey("", "bob@example.com"); other == senderKey {
		t.Fatal("different senders with empty subject must produce different thread keys")
	}
	// Sender fallback is namespaced with NUL so a literal subject cannot collide with it.
	if literal := ThreadKey("from:alice@example.com", ""); literal == senderKey {
		t.Fatal("literal subject collided with subjectless sender namespace")
	}

	// Empty subject and empty/whitespace sender preserve the original empty-string SHA-1 prefix.
	emptyHash := sha1.Sum(nil)
	wantEmpty := hex.EncodeToString(emptyHash[:6])
	for _, from := range []string{"", "   \t\n"} {
		if got := ThreadKey("Re: ", from); got != wantEmpty {
			t.Fatalf("ThreadKey(empty, %q) = %q, want %q", from, got, wantEmpty)
		}
	}
}

func TestReceipt(t *testing.T) {
	if got := Receipt("<msg-1@example.com>", "a@example.com", "2026-01-01T00:00:00Z", "subj", "snip"); got != "id:<msg-1@example.com>" {
		t.Fatalf("Receipt with Message-ID = %q, want %q", got, "id:<msg-1@example.com>")
	}

	// Empty Message-ID falls back to SHA-256 over NUL-delimited fields.
	got := Receipt("", "alice@example.com", "2026-01-01T00:00:00Z", "Hello", "Preview")
	want := fmt.Sprintf("hash:%x", sha256.Sum256([]byte("alice@example.com\x002026-01-01T00:00:00Z\x00Hello\x00Preview")))
	if got != want {
		t.Fatalf("Receipt fallback = %q, want %q", got, want)
	}

	// NUL delimiters prevent cross-field concatenation collisions.
	r1 := Receipt("", "a", "bc", "d", "ef")
	r2 := Receipt("", "ab", "c", "de", "f")
	if r1 == r2 {
		t.Fatalf("NUL field delimiter failed to prevent collision: %q", r1)
	}
}

func TestWithoutReplays(t *testing.T) {
	type item struct {
		uid uint32
		id  string
	}
	receiptOf := func(m item) string { return Receipt(m.id, "", "", "", "") }

	page := []item{
		{uid: 1, id: "m1"},
		{uid: 2, id: "m2"},
		{uid: 3, id: "m2"}, // same Message-ID in current generation
		{uid: 4, id: "m3"},
	}

	// Nil or empty previous map returns page as-is without calling receipt.
	if got := WithoutReplays(page, nil, nil); !slices.Equal(got, page) {
		t.Fatalf("nil previous: got %+v, want %+v", got, page)
	}
	if got := WithoutReplays(page, map[string]bool{}, nil); !slices.Equal(got, page) {
		t.Fatalf("empty previous: got %+v, want %+v", got, page)
	}

	// Only entries with value true are filtered; input slice is not mutated.
	orig := slices.Clone(page)
	prev := map[string]bool{
		"id:m1": true,
		"id:m3": false,
	}
	got := WithoutReplays(page, prev, receiptOf)
	want := []item{
		{uid: 2, id: "m2"},
		{uid: 3, id: "m2"},
		{uid: 4, id: "m3"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("WithoutReplays = %+v, want %+v", got, want)
	}
	if !slices.Equal(page, orig) {
		t.Fatalf("WithoutReplays mutated caller slice: %+v != %+v", page, orig)
	}

	// Nil and empty pages with non-empty previous stay empty safely.
	if got := WithoutReplays([]item(nil), prev, receiptOf); len(got) != 0 {
		t.Fatalf("nil page returned %+v", got)
	}
	if got := WithoutReplays([]item{}, prev, receiptOf); len(got) != 0 {
		t.Fatalf("empty page returned %+v", got)
	}
}

func TestThreads(t *testing.T) {
	type msg struct {
		uid    uint32
		thread string
		tag    string
	}
	threadOf := func(m msg) string { return m.thread }
	uidOf := func(m msg) uint32 { return m.uid }

	t.Run("first-appearance group order, uid ascending, deduplicated by uid", func(t *testing.T) {
		page := []msg{
			{uid: 30, thread: "tB", tag: "b-30"},
			{uid: 20, thread: "tA", tag: "a-20"},
			{uid: 10, thread: "tB", tag: "b-10"},
			{uid: 20, thread: "tB", tag: "dup-uid-ignored"},
			{uid: 5, thread: "tA", tag: "a-5"},
			{uid: 40, thread: "tC", tag: "c-40"},
		}
		var keys []string
		got := make(map[string][]msg)
		for k, list := range Threads(page, threadOf, uidOf) {
			keys = append(keys, k)
			got[k] = list
		}
		if !slices.Equal(keys, []string{"tB", "tA", "tC"}) {
			t.Fatalf("thread order = %v, want [tB tA tC]", keys)
		}
		if !slices.Equal(got["tB"], []msg{{uid: 10, thread: "tB", tag: "b-10"}, {uid: 30, thread: "tB", tag: "b-30"}}) {
			t.Fatalf("tB = %+v", got["tB"])
		}
		if !slices.Equal(got["tA"], []msg{{uid: 5, thread: "tA", tag: "a-5"}, {uid: 20, thread: "tA", tag: "a-20"}}) {
			t.Fatalf("tA = %+v", got["tA"])
		}
		if !slices.Equal(got["tC"], []msg{{uid: 40, thread: "tC", tag: "c-40"}}) {
			t.Fatalf("tC = %+v", got["tC"])
		}
	})

	t.Run("empty and nil pages yield nothing", func(t *testing.T) {
		for _, p := range [][]msg{nil, {}} {
			count := 0
			for range Threads(p, threadOf, uidOf) {
				count++
			}
			if count != 0 {
				t.Fatalf("expected 0 yields for empty page, got %d", count)
			}
		}
	})

	t.Run("early break stops iteration cleanly", func(t *testing.T) {
		page := []msg{
			{uid: 1, thread: "t1"},
			{uid: 2, thread: "t2"},
			{uid: 3, thread: "t3"},
		}
		var seen []string
		for k := range Threads(page, threadOf, uidOf) {
			seen = append(seen, k)
			break
		}
		if !slices.Equal(seen, []string{"t1"}) {
			t.Fatalf("early break saw %v, want [t1]", seen)
		}
	})
}

func TestIdentityConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				if StripSubjectPrefix("Re: [team] 回复：Status") != "Status" {
					t.Errorf("unexpected StripSubjectPrefix result")
					return
				}
				if k := ThreadKey("Re: Status", "a@example.com"); len(k) != 12 {
					t.Errorf("unexpected ThreadKey %q", k)
					return
				}
				if FolderKey("acc", "INBOX") != "acc" {
					t.Errorf("unexpected FolderKey")
					return
				}
			}
		}()
	}
	wg.Wait()
}
