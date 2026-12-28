package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBookmarksParsesMultipleLinkHeadersAndQuotedCommas(t *testing.T) {
	t.Run("separate Link headers with prev before next", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Total-Count", "90")
			w.Header().Add("Link", fmt.Sprintf(`<%s/api/bookmarks?offset=0&limit=30>; rel="prev"`, srv.URL))
			w.Header().Add("Link", fmt.Sprintf(`<%s/api/bookmarks?offset=60&limit=30>; rel="next"`, srv.URL))
			_ = json.NewEncoder(w).Encode([]bookmark{sampleBookmark()})
		}))
		defer srv.Close()

		c := newClient(srv.URL, testToken)
		page, err := c.bookmarks(t.Context(), "unread", "", 30)
		if err != nil {
			t.Fatalf("bookmarks: %v", err)
		}
		if !page.HasMore || page.NextPage != 60 {
			t.Fatalf("got HasMore=%v NextPage=%d, want true and 60", page.HasMore, page.NextPage)
		}
	})

	t.Run("comma inside Link target URI", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Total-Count", "60")
			w.Header().Set("Link", fmt.Sprintf(`<%s/api/bookmarks?labels=go,rust&offset=30&limit=30>; rel="next", <%s/api/bookmarks?offset=0&limit=30>; rel="first"`, srv.URL, srv.URL))
			_ = json.NewEncoder(w).Encode([]bookmark{sampleBookmark()})
		}))
		defer srv.Close()

		c := newClient(srv.URL, testToken)
		page, err := c.bookmarks(t.Context(), "unread", "", 0)
		if err != nil {
			t.Fatalf("bookmarks with comma in URI: %v", err)
		}
		if !page.HasMore || page.NextPage != 30 {
			t.Fatalf("got HasMore=%v NextPage=%d, want true and 30", page.HasMore, page.NextPage)
		}
	})
}

func TestArticleChecksTokenAndHandlesRateLimit(t *testing.T) {
	t.Run("unconfigured token fails before network", func(t *testing.T) {
		hit := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit = true
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		c := newClient(srv.URL, "")
		if _, err := c.article(t.Context(), "bm_42"); err == nil {
			t.Fatal("expected error for missing token")
		}
		if hit {
			t.Fatal("article sent HTTP request without configured token")
		}
	})

	t.Run("429 returns errRateLimited", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		c := newClient(srv.URL, testToken)
		_, err := c.article(t.Context(), "bm_42")
		if !errors.Is(err, errRateLimited) {
			t.Fatalf("article 429 err = %v, want errRateLimited", err)
		}
	})
}
