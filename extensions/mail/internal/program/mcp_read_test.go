package program

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func TestMCPMailboxes(t *testing.T) {
	srv := newTestIMAPCaps(t, imap.CapSet{imap.CapIMAP4rev1: {}})
	srv.ignoreListReturn(t)
	if err := srv.user.Create(" Reports ", nil); err != nil {
		t.Fatal(err)
	}
	srv.appendMessage(t, " Reports ", rawMessage("Sample", "sender@example.com", "Example"))
	srv.appendMessage(t, " Reports ", rawMessage("Older", "sender@example.com", "Example"), imap.FlagSeen)
	s := newServiceWithAccount(t, srv)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	res := s.Call(ctx, ToolMailboxes, json.RawMessage(`{"account_id":"acc_test"}`), nil)
	out := res.Content[0].Text
	for _, want := range []string{`mailbox=" Reports " role="" unseen=1 total=2`, `mailbox="INBOX" role="inbox"`, `role="sent"`, `role="drafts"`, `role="trash"`, `role="archive"`, `role="junk"`} {
		if res.IsError || !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	for _, bad := range []string{`{`, `{}`, `{"account_id":" "}`, `{"account_id":"other"}`} {
		if !s.Call(ctx, ToolMailboxes, json.RawMessage(bad), nil).IsError {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestMailboxesConnectorAccess(t *testing.T) {
	s := newServiceWithAccount(t, newTestIMAP(t))
	dispatch := s.Methods(testManifest(t))
	for _, method := range []string{"tools.list", "actions.list"} {
		v, err := dispatch(t.Context(), method, json.RawMessage(`{"contribution":"mail"}`))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(v)
		if err != nil || strings.Contains(string(raw), ToolMailboxes) != (method == "tools.list") {
			t.Fatalf("%s: %v", method, err)
		}
	}
	if _, err := dispatch(t.Context(), "tools.list", json.RawMessage(`{"contribution":"other"}`)); err == nil {
		t.Fatal("accepted another connector")
	}
	if _, err := dispatch(t.Context(), "actions.describe", json.RawMessage(`{"contribution":"mail","name":"mail_mailboxes","args":{}}`)); err == nil {
		t.Fatal("treated folder listing as a write")
	}
}

func TestMCPHTMLLinks(t *testing.T) {
	const markup = `<a href="https://example.com/get?a=1&amp;b=2"><b>查看</b>图册</a>
 <a href="https://example.com/get?a=1&amp;b=2">Again</a>
 <a href="http://example.com/help">Help &amp;   info</a>
 <a href="jav&#x61;script:alert(1)">Bad</a><a href="data:text/html,bad">Bad</a>
 <a href="https:///bad">Bad</a><a href="https://user@example.com/">Bad</a>
 <a href="//example.com">Bad</a><a href="#here">Bad</a>
 <a href="https://example.com/a&#10;b">Bad</a><a href="https://example.com/open.gif">Bad</a>
 <a href="https://example.com/blank">&nbsp;&#8203;</a>
 <a href="https://example.com/image"><img src="https://example.com/pixel"></a>
 <div style="display: none"><a href="https://example.com/hidden">Bad</a></div>
 <a hidden href="https://example.com/hidden">Bad</a>
 <script><a href="https://example.com/evil">Bad</a></script>`
	want := "HTML links (untrusted):\n- \"查看图册\" https://example.com/get?a=1&b=2\n- \"Help & info\" http://example.com/help\n"
	if got := htmlLinks(markup); got != want {
		t.Fatalf("links = %q", got)
	}
	var many strings.Builder
	for i := range 100 {
		fmt.Fprintf(&many, `<a href="https://example.com/%d">action</a>`, i)
	}
	if got := htmlLinks(many.String()); strings.Count(got, "https://") != linkCount {
		t.Fatalf("link count: %q", got)
	}
	huge := `<a href="https://example.com/` + strings.Repeat("x", linkListBytes) + `">Long</a>`
	if got := htmlLinks(huge + markup); got != want {
		t.Fatal("oversize URL was cut or hid later links")
	}
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	for _, content := range []string{"text/html; charset=utf-8\r\n\r\n" + markup,
		"multipart/alternative; boundary=alt\r\n\r\n--alt\r\nContent-Type: text/plain\r\n\r\nPlain\r\n--alt\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + markup + "\r\n--alt--\r\n"} {
		uid := srv.appendMessage(t, "INBOX", "Subject: Example\r\nMIME-Version: 1.0\r\nContent-Type: "+content)
		args := fmt.Appendf(nil, `{"account_id":"acc_test","uid":%d}`, uid)
		res := s.Call(t.Context(), ToolRead, args, nil)
		got := res.Content[0].Text
		if res.IsError || !strings.Contains(got, want) || strings.Contains(got, "javascript:") || (strings.HasPrefix(content, "multipart") && !strings.Contains(got, "Plain")) {
			t.Fatalf("preview: %s", got)
		}
	}
}

func TestReadMessagePageBoundaries(t *testing.T) {
	body := strings.Repeat("x", bodyPageBytes) + "last"
	msg := &MailMessage{Text: body, BodyDegraded: true}
	preview := readMessage(msg, "", 0).Content[0].Text
	if !strings.Contains(preview, "next_offset=6144 [MIME decoding incomplete]") || strings.Contains(preview, "last") {
		t.Fatal("missing warning or wrong preview boundary")
	}
	if got := readMessage(msg, "", bodyPageBytes).Content[0].Text; !strings.HasSuffix(got, "\nlast") || strings.Contains(got, "next_offset") {
		t.Fatal("offset-only continuation lost the last page")
	}
	if got := readMessage(msg, "text", len(body)).Content[0].Text; !strings.HasSuffix(got, "\n") || strings.Contains(got, "next_offset") {
		t.Fatal("end of body did not terminate")
	}
}

func TestMCPBodyPages(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	for _, part := range []string{"text", "html"} {
		media, body := "plain", " "+strings.Repeat("行🌱", 3100)+"\r\n "
		if part == "html" {
			media, body = "html", "<table>"+strings.Repeat("<tr><td>行🌱</td></tr>", 8500)+"</table>\r\n"
		}
		uid := srv.appendMessage(t, "INBOX", "Subject: Example\r\nContent-Type: text/"+media+"; charset=utf-8\r\n\r\n"+body)
		call := func(part string, offset int) toolResult {
			return s.Call(t.Context(), ToolRead, fmt.Appendf(nil, `{"account_id":"acc_test","uid":%d,"part":%q,"offset":%d}`, uid, part, offset), nil)
		}
		preview := call("", 0).Content[0].Text
		if !strings.Contains(preview, "next_offset=") || len(preview) > bodyPageBytes+1024 {
			t.Fatalf("preview size %d, missing continuation or oversized", len(preview))
		}
		var got strings.Builder
		for got.Len() < len(body) {
			res := call(part, got.Len())
			meta, page, ok := strings.Cut(res.Content[0].Text, "\n")
			want := fmt.Sprintf("part=%s offset=%d total_bytes=%d", part, got.Len(), len(body))
			if res.IsError || !ok || len(page) == 0 || len(page) > bodyPageBytes || !utf8.ValidString(page) {
				t.Fatalf("bad page at %d: %.100s", got.Len(), meta)
			}
			got.WriteString(page)
			if got.Len() < len(body) {
				want += fmt.Sprintf(" next_offset=%d", got.Len())
			}
			if meta != want {
				t.Fatalf("%q want %q", meta, want)
			}
		}
		if got.String() != body {
			t.Fatal("body changed during paging")
		}
		if !s.Call(t.Context(), ToolRead, json.RawMessage(`{"account_id":"acc_test","uid":0}`), nil).IsError {
			t.Fatal("accepted wildcard UID")
		}
		for _, bad := range []int{-1, len(body) + 1, strings.Index(body, "行") + 1} {
			if !call(part, bad).IsError {
				t.Fatalf("accepted offset %d", bad)
			}
		}
		if !call("other", 0).IsError || (part == "text" && !call("html", 0).IsError) {
			t.Fatal("accepted unavailable part")
		}
		if m, err := s.GetMessage(t.Context(), "acc_test", uint32(uid), "INBOX"); err != nil || m.Seen {
			t.Fatal("page reads must leave the message unseen")
		}
	}
}

// A QQ-like server leaves non-ASCII TEXT unanswered and ignores ASCII TEXT.
// Only override the dial target, so the real account host selects the policy.
func TestQQHeaderSearch(t *testing.T) {
	srv := newTestIMAPCaps(t, imap.CapSet{imap.CapIMAP4rev1: {}})
	srv.qqSearch.Store(true)
	defer close(srv.release)
	s := newServiceWithAccount(t, srv)
	s.mu.Lock()
	s.accts["acc_test"].IMAPHost = "IMAP.QQ.COM."
	s.mu.Unlock()
	s.imapDial = func(*MailAccount) (*imapclient.Client, error) { return dialAndLogin(srv.testAccount(), "", nil) }
	s.scan = localScan{batch: 1, budget: 1, time: time.Minute}
	srv.appendMessage(t, "INBOX", rawMessage("Example ORBIT 星图", "demo@example.com", "Example"))
	newer := srv.appendMessage(t, "INBOX", rawMessage("Update", "notice@example.com", "ORBIT 星图"))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for _, q := range []string{"星图", "orbit"} {
		opts := ListOptions{AccountID: "acc_test", Query: q}
		first, err := s.ListMessages(ctx, opts)
		if err != nil || !first.HeadersOnly || len(first.Messages) != 0 || !first.HasMore || first.NextBeforeUID != uint32(newer) {
			t.Fatalf("first %q: %+v %v", q, first, err)
		}
		opts.BeforeUID = first.NextBeforeUID
		next, err := s.ListMessages(ctx, opts)
		if err != nil || !next.HeadersOnly || len(next.Messages) != 1 || next.Messages[0].Subject != "Example ORBIT 星图" || next.HasMore {
			t.Fatalf("next %q: %+v %v", q, next, err)
		}
	}
	all, err := s.ListMessages(ctx, ListOptions{AccountID: "acc_test"})
	if err != nil || all.HeadersOnly || len(all.Messages) != 2 || srv.keywords.Load() != 0 {
		t.Fatalf("browse=%+v err=%v keyword searches=%d", all, err, srv.keywords.Load())
	}
}

func TestCustomServerKeepsBodySearch(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	srv.appendMessage(t, "INBOX", rawMessage("Update", "sender@example.com", "bodyonly"))
	srv.appendMessage(t, "INBOX", rawMessage("Other", "sender@example.com", "Example"))
	res, err := s.ListMessages(t.Context(), ListOptions{AccountID: "acc_test", Query: "bodyonly"})
	if err != nil || res.HeadersOnly || len(res.Messages) != 1 || res.Messages[0].Subject != "Update" {
		t.Fatalf("search: %+v %v", res, err)
	}
}
