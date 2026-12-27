package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHardeningHubRejectsOversizedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"machines":[{"id":"m1","name":"` + strings.Repeat("a", (8<<20)+1024) + `"}]}`))
	}))
	defer srv.Close()

	_, err := New(srv.URL, "tok", nil).Machines(context.Background())
	if err == nil {
		t.Fatal("expected oversized response error")
	}
	if !strings.Contains(LogText(err), "too large") {
		t.Fatalf("expected explicit too large detail, got: %s", LogText(err))
	}
}

func TestHardeningHubRejectsInvalidStep(t *testing.T) {
	for _, step := range []int{-60, 86401, 600_000_000} {
		t.Run(fmt.Sprintf("step_%d", step), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprintf(w, `{"usage":{"step":%d,"points":[{"t":1700000000,"in":100}]}}`, step)
			}))
			defer srv.Close()

			_, err := New(srv.URL, "tok", nil).Usage(context.Background(), "m1", "24h", "alpha", "cli")
			if err == nil {
				t.Fatalf("step %d was accepted, want bad answer error", step)
			}
			var he *Error
			if !errors.As(err, &he) || he.Kind != ErrKindBadAnswer {
				t.Fatalf("step %d error = %v, want *Error with ErrKindBadAnswer", step, err)
			}
		})
	}
	// Defense in depth: bucketsOf itself also caps expansion when called with an unvalidated Step.
	got := bucketsOf(Series{Step: 600_000_000, Points: []Point{{T: 1700000000, Step: 600_000_000, In: 100}}}, "alpha", "cli", true)
	if len(got) != maxStepSeconds/60 {
		t.Fatalf("bucketsOf produced %d buckets, want cap %d", len(got), maxStepSeconds/60)
	}
}

func TestHardeningHubRejectsEmptyJSONResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"200 empty", http.StatusOK, ""},
		{"204 no content", http.StatusNoContent, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c := New(srv.URL, "tok", nil)
			if _, err := c.Machines(context.Background()); err == nil {
				t.Fatal("Machines accepted an empty body")
			} else {
				var he *Error
				if !errors.As(err, &he) || he.Kind != ErrKindBadAnswer {
					t.Fatalf("Machines error = %v, want ErrKindBadAnswer", err)
				}
			}
			if _, _, err := c.Shares(context.Background(), "m1", "24h"); err == nil {
				t.Fatal("Shares accepted an empty body")
			}
			// Notify expects no JSON response body and must keep accepting empty 200/204.
			if err := c.Notify(context.Background(), "title", "body", "id"); err != nil {
				t.Fatalf("Notify rejected empty %d response: %v", tc.status, err)
			}
		})
	}
}
