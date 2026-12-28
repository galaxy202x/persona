package mailwire

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

type concThreadItem struct {
	uid    uint32
	thread string
}

func concThreadOf(m concThreadItem) string { return m.thread }
func concUIDOf(m concThreadItem) uint32    { return m.uid }

// refThreadKey computes the persisted thread key independently of the
// production helper so the concurrency test does not compare a function with
// itself.
func refThreadKey(subject, from string) string {
	s := strings.ToLower(strings.Join(strings.Fields(subject), " "))
	if sender := strings.TrimSpace(from); s == "" && sender != "" {
		s = "\x00from:" + strings.ToLower(sender)
	}
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:6])
}

func refReceiptHash(from, date, subject, snippet string) string {
	sum := sha256.Sum256([]byte(from + "\x00" + date + "\x00" + subject + "\x00" + snippet))
	return "hash:" + hex.EncodeToString(sum[:])
}

// TestStatelessHelpersConcurrent runs every stateless mailwire helper from many
// goroutines under -race, sharing read-only inputs and comparing against
// values computed once before the goroutines start. No goroutine calls
// testing.T methods; each reports into its own result slot.
func TestStatelessHelpersConcurrent(t *testing.T) {
	const workers = 16
	const iters = 100

	// Shared read-only fixtures and their expected results.
	const (
		account = "acc-concurrent"
		mailbox = "Work:m:/2026/\u5f52\u6863"
		subject = "  Re: [team] Fwd: \u56de\u590d\uff1a Project Update"
		from    = "Alice@Example.com"
	)
	nonInboxKey := account + ":m:" + base64.RawURLEncoding.EncodeToString([]byte(mailbox))
	expectedStrip := "Project Update"
	expectedThread := refThreadKey("Project Update", from)
	expectedReceiptID := "id:<m1@example.com>"
	expectedReceiptHash := refReceiptHash(from, "2026-01-01T00:00:00Z", "Subject", "Snippet")

	page := []concThreadItem{
		{uid: 30, thread: "tB"},
		{uid: 20, thread: "tA"},
		{uid: 10, thread: "tB"},
		{uid: 20, thread: "tA"}, // duplicate UID, must be skipped
		{uid: 5, thread: "tA"},
		{uid: 40, thread: "tC"},
	}
	replayPage := []propReplayItem{
		{uid: 1, id: "m1", seq: 0},
		{uid: 2, id: "m2", seq: 1},
		{uid: 3, id: "m3", seq: 2},
	}
	replayPrev := map[string]bool{"id:m1": true, "id:m3": false}
	expectedReplay := []propReplayItem{
		{uid: 2, id: "m2", seq: 1},
		{uid: 3, id: "m3", seq: 2},
	}

	expectedThreads := map[string][]concThreadItem{
		"tB": {{uid: 10, thread: "tB"}, {uid: 30, thread: "tB"}},
		"tA": {{uid: 5, thread: "tA"}, {uid: 20, thread: "tA"}},
		"tC": {{uid: 40, thread: "tC"}},
	}
	expectedThreadOrder := []string{"tB", "tA", "tC"}

	singleOutcome := MoveOutcome{Single: &MoveResult{Mailbox: "Archive", UID: 42, UIDValidity: 7}}
	const expectedSingleJSON = `{"mailbox":"Archive","uid":42,"uid_validity":7}`
	batchOutcome := MoveOutcome{Batch: &BatchMoveResult{
		Mailbox: "Archive",
		Total:   2,
		Moved:   1,
		Missing: 1,
		Results: []BatchMoveItem{
			{UID: 10, Status: BatchMoveMoved, DestUID: 99, DestUIDValidity: 5},
			{UID: 11, Status: BatchMoveMissing, Code: "not_found", Message: "message vanished"},
		},
	}}
	const expectedBatchJSON = `{"mailbox":"Archive","total":2,"moved":1,"missing":1,"failed":0,"partial":0,"unknown":0,"skipped":0,"results":[{"uid":10,"status":"moved","dest_uid":99,"dest_uid_validity":5},{"uid":11,"status":"missing","code":"not_found","error":"message vanished"}]}`
	sharedMsg := MailMessage{
		MailSummary: MailSummary{
			AccountID: account,
			Mailbox:   "INBOX",
			UID:       7,
			MessageID: "<m7@example.com>",
			Subject:   "Hello \u4e2d\u6587",
			From:      Address{Name: "Alice", Email: from},
			To:        []Address{{Email: "bob@example.com"}},
			Date:      "2026-12-01T00:00:00Z",
			Seen:      true,
		},
		Cc:         []Address{{Email: "cc@example.com"}},
		Text:       "plain",
		HTML:       "<p>plain</p>",
		References: []string{"<m5@example.com>", "<m6@example.com>"},
		OpenURL:    "https://mail.example.com/7",
	}
	sharedRaw := []byte(`{"account_id":"a1","to":[{"email":"to@example.com"}],"subject":"Hi","text":"Body","references":["<1@x>","<2@x>"]}`)
	expectedMessageIDs := MessageIDs("<1@x> <2@x>")

	errs := make([]error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				if got := FolderKey(account, "INBOX"); got != account {
					errs[slot] = fmt.Errorf("FolderKey INBOX = %q", got)
					return
				}
				if got := FolderKey(account, mailbox); got != nonInboxKey {
					errs[slot] = fmt.Errorf("FolderKey non-INBOX = %q, want %q", got, nonInboxKey)
					return
				}
				if got := StripSubjectPrefix(subject); got != expectedStrip {
					errs[slot] = fmt.Errorf("StripSubjectPrefix = %q, want %q", got, expectedStrip)
					return
				}
				if got := ThreadKey(subject, from); got != expectedThread {
					errs[slot] = fmt.Errorf("ThreadKey = %q, want %q", got, expectedThread)
					return
				}
				if got := Receipt("<m1@example.com>", from, "2026-01-01T00:00:00Z", "Subject", "Snippet"); got != expectedReceiptID {
					errs[slot] = fmt.Errorf("Receipt id = %q, want %q", got, expectedReceiptID)
					return
				}
				if got := Receipt("", from, "2026-01-01T00:00:00Z", "Subject", "Snippet"); got != expectedReceiptHash {
					errs[slot] = fmt.Errorf("Receipt hash = %q, want %q", got, expectedReceiptHash)
					return
				}
				if got := WithoutReplays(replayPage, replayPrev, propReplayReceipt); !slices.Equal(got, expectedReplay) {
					errs[slot] = fmt.Errorf("WithoutReplays = %+v, want %+v", got, expectedReplay)
					return
				}
				var keys []string
				groups := make(map[string][]concThreadItem)
				for key, list := range Threads(page, concThreadOf, concUIDOf) {
					keys = append(keys, key)
					groups[key] = list
				}
				if !slices.Equal(keys, expectedThreadOrder) {
					errs[slot] = fmt.Errorf("Threads order = %v, want %v", keys, expectedThreadOrder)
					return
				}
				for key, want := range expectedThreads {
					if !slices.Equal(groups[key], want) {
						errs[slot] = fmt.Errorf("Threads group %q = %+v, want %+v", key, groups[key], want)
						return
					}
				}
				raw, err := json.Marshal(singleOutcome)
				if err != nil || string(raw) != string(expectedSingleJSON) {
					errs[slot] = fmt.Errorf("single MoveOutcome marshal = %s (%v), want %s", raw, err, expectedSingleJSON)
					return
				}
				raw, err = json.Marshal(batchOutcome)
				if err != nil || string(raw) != string(expectedBatchJSON) {
					errs[slot] = fmt.Errorf("batch MoveOutcome marshal = %s (%v), want %s", raw, err, expectedBatchJSON)
					return
				}
				var req SendRequest
				if err := json.Unmarshal(sharedRaw, &req); err != nil || req.References != expectedMessageIDs {
					errs[slot] = fmt.Errorf("SendRequest references unmarshal = %q (%v), want %q", req.References, err, expectedMessageIDs)
					return
				}
				var ids MessageIDs
				if err := json.Unmarshal([]byte(`123`), &ids); err == nil {
					errs[slot] = fmt.Errorf("MessageIDs accepted invalid number")
					return
				}
				raw, err = json.Marshal(sharedMsg)
				if err != nil {
					errs[slot] = fmt.Errorf("MailMessage marshal: %v", err)
					return
				}
				out := string(raw)
				for _, fragment := range []string{
					`"account_id":"acc-concurrent"`,
					`"uid":7`,
					`"message_id":"\u003cm7@example.com\u003e"`,
					"\"subject\":\"Hello \u4e2d\u6587\"",
					`"references":["\u003cm5@example.com\u003e","\u003cm6@example.com\u003e"]`,
					`"open_url":"https://mail.example.com/7"`,
				} {
					if !strings.Contains(out, fragment) {
						errs[slot] = fmt.Errorf("MailMessage JSON missing %s: %s", fragment, out)
						return
					}
				}
				if strings.Contains(out, "BodyDegraded") || strings.Contains(out, "body_degraded") {
					errs[slot] = fmt.Errorf("MailMessage JSON leaked BodyDegraded: %s", out)
					return
				}
				var back MailMessage
				if err := json.Unmarshal(raw, &back); err != nil {
					errs[slot] = fmt.Errorf("MailMessage unmarshal: %v", err)
					return
				}
				if back.AccountID != account || back.Mailbox != "INBOX" || back.UID != 7 ||
					back.MessageID != "<m7@example.com>" || back.Subject != "Hello \u4e2d\u6587" ||
					back.From != (Address{Name: "Alice", Email: from}) || len(back.To) != 1 || back.To[0].Email != "bob@example.com" ||
					back.Seen != true || len(back.Cc) != 1 || back.Cc[0].Email != "cc@example.com" ||
					back.Text != "plain" || back.HTML != "<p>plain</p>" ||
					len(back.References) != 2 || back.References[0] != "<m5@example.com>" || back.References[1] != "<m6@example.com>" ||
					back.OpenURL != "https://mail.example.com/7" {
					errs[slot] = fmt.Errorf("MailMessage round trip mismatch: %+v", back)
					return
				}
				if got := ErrorCode(fmt.Errorf("wrapped: %w", ErrMaybeSent)); got != "maybe_sent" {
					errs[slot] = fmt.Errorf("ErrorCode = %q, want maybe_sent", got)
					return
				}
				if err := ServiceError("mail_timeout"); err == nil || !errors.Is(err, ErrTimedOut) {
					errs[slot] = fmt.Errorf("ServiceError(mail_timeout) = %v, want ErrTimedOut", err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	for slot, err := range errs {
		if err != nil {
			t.Errorf("worker %d: %v", slot, err)
		}
	}
}
