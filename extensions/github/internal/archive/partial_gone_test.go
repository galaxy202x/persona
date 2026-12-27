package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

func TestPartialThreadGoneClearsCursorAndResumesArchive(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)

	for _, tc := range []struct {
		name        string
		partialCode int
		partialBody string
		partialErr  error
		wantErr     bool
	}{
		{
			name:        "404 deleted thread clears partial and continues",
			partialCode: http.StatusNotFound,
			partialErr:  fmt.Errorf("GitHub GET /repos/example-org/example-repo/issues/7: 404 Not Found"),
			wantErr:     false,
		},
		{
			name:        "410 gone thread clears partial and continues",
			partialCode: http.StatusGone,
			partialErr:  fmt.Errorf("GitHub GET /repos/example-org/example-repo/issues/7: 410 Gone"),
			wantErr:     false,
		},
		{
			name:        "moved thread clears partial and continues",
			partialCode: http.StatusOK,
			partialBody: `{"number":99,"title":"Moved","state":"open","repository_url":"https://api.github.com/repos/other-org/other-repo","updated_at":"2026-11-01T10:00:00Z"}`,
			wantErr:     false,
		},
		{
			name:        "500 transient error keeps partial for retry",
			partialCode: http.StatusInternalServerError,
			partialErr:  fmt.Errorf("GitHub GET /repos/example-org/example-repo/issues/7: 500 Internal Server Error"),
			wantErr:     true,
		},
		{
			name:        "429 rate limit keeps partial for retry",
			partialCode: http.StatusTooManyRequests,
			partialErr:  fmt.Errorf("GitHub GET /repos/example-org/example-repo/issues/7: 429 rate limit"),
			wantErr:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request(func(_ context.Context, _, path string, _ http.Header, out any) (int, http.Header, error) {
				switch {
				case path == "/repos/example-org/example-repo/issues/7":
					if tc.partialErr != nil {
						return tc.partialCode, http.Header{}, tc.partialErr
					}
					_ = json.Unmarshal([]byte(tc.partialBody), out)
					return tc.partialCode, http.Header{}, nil
				case strings.HasPrefix(path, "/search/issues?"):
					body := fmt.Sprintf(`{"total_count":1,"items":[{"number":8,"title":"Next issue","state":"open","user":{"login":"alice"},"body":"hello","repository_url":"https://api.github.com/repos/example-org/example-repo","created_at":%q,"updated_at":%q}]}`,
						t1.Format(time.RFC3339), t1.Format(time.RFC3339))
					_ = json.Unmarshal([]byte(body), out)
					return http.StatusOK, http.Header{}, nil
				case strings.HasPrefix(path, "/repos/example-org/example-repo/issues/8/comments"):
					_ = json.Unmarshal([]byte(`[]`), out)
					return http.StatusOK, http.Header{}, nil
				default:
					return http.StatusNotFound, http.Header{}, fmt.Errorf("unexpected path %s", path)
				}
			})

			a := NewArchive(req, func() bool { return false }, func() bool { return false }, 0, ArchiveForget)
			initial := encode(ArchiveCursor{
				Since:   t0,
				Partial: &ghwire.ArchivePartial{Repo: "example-org/example-repo", Number: 7, At: t0},
			})
			batches, next, _, err := a.Changes(context.Background(), initial, 10, "me")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (next=%s)", next)
				}
				if next != initial {
					t.Fatalf("transient error modified cursor: got %s, want %s", next, initial)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(batches) != 1 || batches[0].Chat.ID != "example-org-example-repo-8" {
				t.Fatalf("expected archive to resume with issue #8, got %+v", batches)
			}
			var nextCur ArchiveCursor
			if err := json.Unmarshal([]byte(next), &nextCur); err != nil {
				t.Fatalf("decode next cursor: %v", err)
			}
			if nextCur.Partial != nil {
				t.Fatalf("gone partial thread remained in cursor: %+v", nextCur.Partial)
			}
		})
	}
}

func TestValidArchiveRepoRejectsQueryAndFragmentInjection(t *testing.T) {
	for _, bad := range []string{
		"",
		"only-owner",
		"owner/repo/extra",
		"../repo",
		"owner/..",
		"./repo",
		"owner/.",
		"owner/repo?per_page=1",
		"owner/repo#frag",
		"owner/repo%2fother",
		"owner/repo with space",
	} {
		if validArchiveRepo(bad) {
			t.Errorf("validArchiveRepo(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{
		"example-org/example-repo",
		"org_1/repo.go-2",
	} {
		if !validArchiveRepo(good) {
			t.Errorf("validArchiveRepo(%q) = false, want true", good)
		}
	}
}
