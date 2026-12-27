package mailwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
)

func TestServiceErrorsRoundTrip(t *testing.T) {
	cases := []struct {
		name     string
		sentinel error
		code     string
	}{
		{name: "maybe sent", sentinel: ErrMaybeSent, code: "maybe_sent"},
		{name: "timed out", sentinel: ErrTimedOut, code: "mail_timeout"},
		{name: "login refused", sentinel: ErrLoginRefused, code: "mail_login_refused"},
		{name: "no account", sentinel: ErrNoAccount, code: "mail_account_missing"},
		{name: "account exists", sentinel: ErrAccountExists, code: "mail_account_exists"},
	}

	if len(cases) != len(serviceErrors) {
		t.Fatalf("test table covers %d sentinels, serviceErrors has %d", len(cases), len(serviceErrors))
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ErrorCode(tc.sentinel); got != tc.code {
				t.Fatalf("ErrorCode(%v) = %q, want %q", tc.sentinel, got, tc.code)
			}
			wrapped := fmt.Errorf("provider failed: %w", tc.sentinel)
			if got := ErrorCode(wrapped); got != tc.code {
				t.Fatalf("ErrorCode(wrapped) = %q, want %q", got, tc.code)
			}
			joined := errors.Join(errors.New("transport context"), tc.sentinel)
			if got := ErrorCode(joined); got != tc.code {
				t.Fatalf("ErrorCode(joined) = %q, want %q", got, tc.code)
			}

			// Simulate crossing stdio via JSON error code and reconstructing a wrapped error.
			payload, err := json.Marshal(struct {
				Code   string `json:"code"`
				Detail string `json:"detail"`
			}{Code: ErrorCode(wrapped), Detail: "localized diagnostic"})
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Code   string `json:"code"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(payload, &decoded); err != nil {
				t.Fatal(err)
			}

			restored := ServiceError(decoded.Code)
			if restored == nil {
				t.Fatalf("ServiceError(%q) = nil, want %v", decoded.Code, tc.sentinel)
			}
			if !errors.Is(restored, tc.sentinel) {
				t.Fatalf("ServiceError(%q) = %v, errors.Is(..., %v) = false", decoded.Code, restored, tc.sentinel)
			}
			withDetail := fmt.Errorf("%w: %s", restored, decoded.Detail)
			if !errors.Is(withDetail, tc.sentinel) {
				t.Fatalf("wrapped restored error lost sentinel identity for %q", decoded.Code)
			}
		})
	}
}

func TestServiceErrorsFallbackAndPriority(t *testing.T) {
	if got := ErrorCode(nil); got != "" {
		t.Fatalf("ErrorCode(nil) = %q, want empty", got)
	}
	if got := ErrorCode(errors.New("unmapped error")); got != "" {
		t.Fatalf("ErrorCode(unknown) = %q, want empty", got)
	}
	for _, unknown := range []string{"", "unknown", "MAYBE_SENT", "mail_timeout ", " mail_timeout"} {
		if got := ServiceError(unknown); got != nil {
			t.Fatalf("ServiceError(%q) = %v, want nil", unknown, got)
		}
	}

	// Deterministic precedence follows serviceErrors declaration order.
	joined := errors.Join(ErrAccountExists, ErrTimedOut, ErrMaybeSent)
	if got := ErrorCode(joined); got != "maybe_sent" {
		t.Fatalf("ErrorCode(multi-sentinel) = %q, want %q", got, "maybe_sent")
	}
	joined2 := errors.Join(ErrNoAccount, ErrLoginRefused)
	if got := ErrorCode(joined2); got != "mail_login_refused" {
		t.Fatalf("ErrorCode(login+missing) = %q, want %q", got, "mail_login_refused")
	}
}

func TestServiceErrorsConcurrent(t *testing.T) {
	errs := []error{ErrMaybeSent, ErrTimedOut, ErrLoginRefused, ErrNoAccount, ErrAccountExists, errors.New("other"), nil}
	codes := []string{"maybe_sent", "mail_timeout", "mail_login_refused", "mail_account_missing", "mail_account_exists", "other", ""}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				for _, err := range errs {
					code := ErrorCode(err)
					if code != "" && !errors.Is(err, ServiceError(code)) {
						t.Errorf("round-trip mismatch for %v -> %q", err, code)
						return
					}
				}
				for _, code := range codes {
					if err := ServiceError(code); err != nil && ErrorCode(err) != code {
						t.Errorf("reverse mismatch for %q -> %v", code, err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}

func TestMoveOutcomeMarshalJSON(t *testing.T) {
	t.Run("single move", func(t *testing.T) {
		raw, err := json.Marshal(MoveOutcome{
			Single: &MoveResult{Mailbox: "Archive", UID: 42, UIDValidity: 7},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := `{"mailbox":"Archive","uid":42,"uid_validity":7}`
		if string(raw) != want {
			t.Fatalf("got %s, want %s", raw, want)
		}
	})

	t.Run("single move omits zero optional fields", func(t *testing.T) {
		raw, err := json.Marshal(MoveOutcome{
			Single: &MoveResult{Mailbox: "Trash"},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := `{"mailbox":"Trash"}`
		if string(raw) != want {
			t.Fatalf("got %s, want %s", raw, want)
		}
	})

	t.Run("batch move", func(t *testing.T) {
		raw, err := json.Marshal(MoveOutcome{
			Batch: &BatchMoveResult{
				Mailbox: "Archive",
				Total:   2,
				Moved:   1,
				Missing: 1,
				Results: []BatchMoveItem{
					{UID: 10, Status: BatchMoveMoved, DestUID: 99, DestUIDValidity: 5},
					{UID: 11, Status: BatchMoveMissing, Code: "not_found", Message: "message vanished"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		var back BatchMoveResult
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if back.Mailbox != "Archive" || back.Total != 2 || back.Moved != 1 || back.Missing != 1 || len(back.Results) != 2 {
			t.Fatalf("unexpected batch result: %+v", back)
		}
		if back.Results[0].DestUID != 99 || back.Results[1].Message != "message vanished" {
			t.Fatalf("unexpected batch items: %+v", back.Results)
		}
	})

	t.Run("neither set fails", func(t *testing.T) {
		if _, err := json.Marshal(MoveOutcome{}); err == nil {
			t.Fatal("expected error when neither Single nor Batch is set")
		}
	})

	t.Run("both set fails", func(t *testing.T) {
		_, err := json.Marshal(MoveOutcome{
			Single: &MoveResult{Mailbox: "Archive"},
			Batch:  &BatchMoveResult{Mailbox: "Archive"},
		})
		if err == nil {
			t.Fatal("expected error when both Single and Batch are set")
		}
	})
}

func TestServiceConstants(t *testing.T) {
	if ToolAccounts != "mail_accounts" || ToolSearch != "mail_search" || ToolRead != "mail_read" ||
		ToolSend != "mail_send" || ToolMove != "mail_move" || ToolSaveAttachment != "mail_save_attachment" {
		t.Fatal("unexpected MCP tool name constant")
	}
	if MaxSavedAttachment != 25<<20 {
		t.Fatalf("MaxSavedAttachment = %d, want %d", MaxSavedAttachment, 25<<20)
	}
	if MaxBatchMove != 500 {
		t.Fatalf("MaxBatchMove = %d, want 500", MaxBatchMove)
	}
	if MicrosoftClientSetting != "mail.microsoft_client" || MicrosoftClientSealedField != "enc" {
		t.Fatalf("unexpected Microsoft client setting constants: %q / %q", MicrosoftClientSetting, MicrosoftClientSealedField)
	}
}
