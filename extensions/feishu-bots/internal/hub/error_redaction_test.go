package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHubErrorBodyRedactsHostAbsolutePaths(t *testing.T) {
	const secretTok = "hub-secret-bearer-token-123456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("launcher failed at /home/alice/secret.env and C:\\Users\\alice\\secret.txt and \\/workspace\\/repo\\/secret.env with token=" + secretTok))
	}))
	defer srv.Close()

	c := New(srv.URL, secretTok)
	_, err := c.StartConversation(context.Background(), StartRequest{Prompt: "hi"})
	if err == nil {
		t.Fatal("expected HTTP 500 error")
	}
	msg := err.Error()
	for _, forbidden := range []string{secretTok, "/home/alice/secret.env", "C:\\Users\\alice\\secret.txt", `\/workspace\/repo\/secret.env`} {
		if strings.Contains(msg, forbidden) {
			t.Fatalf("hub error leaked %q: %q", forbidden, msg)
		}
	}
	if !strings.Contains(msg, "[local-path]") {
		t.Fatalf("hub error did not mark redacted path: %q", msg)
	}
}
