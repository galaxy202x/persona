package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Ordinary Nextcloud account names, including dotted and email-style names, must keep working.
func TestValidUsernameAcceptsOrdinaryAccounts(t *testing.T) {
	valid := []string{
		"alice",
		"alice.smith",
		"user@example.com",
		"alice_smith-9",
		"Alice.Smith",
		// An internal space is neither leading nor trailing whitespace and is encoded when building URLs.
		"alice smith",
		strings.Repeat("a", maxUsernameBytes),
	}
	for _, username := range valid {
		if !validUsername(username) {
			t.Errorf("validUsername(%q) = false, want true", username)
		}
	}
}

func TestValidUsernameRejectsTraversalSeparatorsAndControlChars(t *testing.T) {
	invalid := []string{
		"",
		".",
		"..",
		" alice",
		"alice ",
		" alice ",
		"alice?x=1",
		"alice#f",
		"alice%2f..",
		"alice%2e%2e",
		"alice%5c",
		"alice/../etc",
		`alice\secret`,
		"ali\x00ce",
		"ali\tce",
		"ali\nce",
		"ali\rce",
		"alice\x7f",
		strings.Repeat("a", maxUsernameBytes+1),
	}
	for _, username := range invalid {
		if validUsername(username) {
			t.Errorf("validUsername(%q) = true, want false", username)
		}
	}
}

// Every entry point validates the username before issuing any HTTP request.
func TestInvalidUsernameNeverReachesServer(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := newClient(srv.URL, "alice", "synthetic-password")
	bad := []string{"..", ".", "alice?x=1", "alice#f", "alice%2f..", "alice/b", `alice\b`, "ali\x00ce", " alice"}
	for _, username := range bad {
		if _, err := c.search(t.Context(), username, "notes"); err == nil {
			t.Errorf("search accepted invalid username %q", username)
		}
		if _, _, err := c.file(t.Context(), username, "Notes/a.md"); err == nil {
			t.Errorf("file accepted invalid username %q", username)
		}
		if err := c.createNote(t.Context(), username, "Notes/a.md", []byte("x")); err == nil {
			t.Errorf("createNote accepted invalid username %q", username)
		}
	}
	mu.Lock()
	got := requests
	mu.Unlock()
	if got != 0 {
		t.Fatalf("server received %d requests for invalid usernames", got)
	}
}

// The username is a single WebDAV path segment, so it must be percent-encoded while dotted and
// email-style names keep their unreserved characters.
func TestUsernameIsPathEscapedInWebDAVURLs(t *testing.T) {
	for _, tc := range []struct {
		username string
		segment  string
	}{
		{"alice.smith", "alice.smith"},
		{"user@example.com", "user@example.com"},
		{"alice smith", "alice%20smith"},
	} {
		t.Run(tc.username, func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.EscapedPath())
				mu.Unlock()
				switch r.Method {
				case "PROPFIND":
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusMultiStatus)
					_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:propstat><d:prop><d:getcontentlength>5</d:getcontentlength><d:getcontenttype>text/markdown</d:getcontenttype></d:prop></d:propstat></d:response></d:multistatus>`))
				case http.MethodGet:
					w.Header().Set("Content-Type", "text/markdown")
					_, _ = w.Write([]byte("hello"))
				case http.MethodPut:
					w.WriteHeader(http.StatusCreated)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			c := newClient(srv.URL, tc.username, "synthetic-password")
			wantPrefix := "/remote.php/dav/files/" + tc.segment + "/"
			if _, _, err := c.file(t.Context(), tc.username, "Notes/a.md"); err != nil {
				t.Fatalf("file: %v", err)
			}
			if err := c.createNote(t.Context(), tc.username, "Notes/b.md", []byte("x")); err != nil {
				t.Fatalf("createNote: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(paths) != 3 { // PROPFIND, GET, PUT
				t.Fatalf("got %d requests, want 3: %v", len(paths), paths)
			}
			for _, p := range paths {
				if !strings.HasPrefix(p, wantPrefix) {
					t.Errorf("path %q does not start with %q", p, wantPrefix)
				}
				if strings.ContainsAny(p, " ") {
					t.Errorf("path %q contains a raw space", p)
				}
			}
		})
	}
}

// A server that omits or forges a small Content-Length must not let the GET body bypass the limit.
func TestFileRejectsBodyLargerThanLimitRegardlessOfContentLength(t *testing.T) {
	for _, declared := range []int64{0, 10} {
		t.Run(fmt.Sprintf("declared=%d", declared), func(t *testing.T) {
			var gets int
			var mu sync.Mutex
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case "PROPFIND":
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusMultiStatus)
					data, _ := xml.Marshal(multistatus{Responses: []fileEntry{{
						Href:          "/remote.php/dav/files/alice/Notes/big.md",
						ContentType:   "text/markdown",
						ContentLength: declared,
					}}})
					_, _ = w.Write(data)
				case http.MethodGet:
					mu.Lock()
					gets++
					mu.Unlock()
					w.Header().Set("Content-Type", "text/markdown")
					_, _ = w.Write(bytes.Repeat([]byte("a"), maxTextFileBytes+1))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			c := newClient(srv.URL, "alice", "synthetic-password")
			_, _, err := c.file(t.Context(), "alice", "Notes/big.md")
			if err == nil || !strings.Contains(err.Error(), "too large") {
				t.Fatalf("error = %v, want oversized-file error", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if gets != 1 {
				t.Fatalf("GET calls = %d, want 1", gets)
			}
		})
	}

	// A body at exactly the limit is accepted even when PROPFIND omitted the length.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:propstat><d:prop><d:getcontentlength>0</d:getcontentlength><d:getcontenttype>text/markdown</d:getcontenttype></d:prop></d:propstat></d:response></d:multistatus>`))
		case http.MethodGet:
			w.Header().Set("Content-Type", "text/markdown")
			_, _ = w.Write(bytes.Repeat([]byte("b"), maxTextFileBytes))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := newClient(srv.URL, "alice", "synthetic-password")
	if _, text, err := c.file(t.Context(), "alice", "Notes/exact.md"); err != nil || len(text) != maxTextFileBytes {
		t.Fatalf("exact-limit file: len=%d err=%v", len(text), err)
	}

	// An honestly reported oversized length is rejected before downloading.
	var gets int
	var mu sync.Mutex
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			data, _ := xml.Marshal(multistatus{Responses: []fileEntry{{
				Href:          "/remote.php/dav/files/alice/Notes/huge.md",
				ContentType:   "text/markdown",
				ContentLength: maxTextFileBytes + 1,
			}}})
			_, _ = w.Write(data)
		case http.MethodGet:
			mu.Lock()
			gets++
			mu.Unlock()
			_, _ = w.Write(bytes.Repeat([]byte("a"), maxTextFileBytes+1))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer big.Close()
	bc := newClient(big.URL, "alice", "synthetic-password")
	if _, _, err := bc.file(t.Context(), "alice", "Notes/huge.md"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("declared-oversized error = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gets != 0 {
		t.Fatalf("GET calls for declared-oversized file = %d, want 0", gets)
	}
}

func TestValidRemotePathRejectsControlCharacters(t *testing.T) {
	for _, p := range []string{
		"Notes/a\x00.md",
		"Notes/a\t.md",
		"Notes/a\n.md",
		"Notes/a\r.md",
		"Notes/a\x7f.md",
	} {
		if validRemotePath(p) {
			t.Errorf("validRemotePath(%q) = true, want false", p)
		}
	}
	for _, p := range []string{
		"Notes/reading.md",
		"50% done notes.md",
		"My Notes/读书 notes.md",
	} {
		if !validRemotePath(p) {
			t.Errorf("validRemotePath(%q) = false, want true", p)
		}
	}
}

// The web root must be stripped only on a path-segment boundary, never from a prefix-sharing folder.
func TestSearchWebrootStrippedOnlyOnSegmentBoundary(t *testing.T) {
	webroot := "/nc"
	entries := []fileEntry{
		{Href: webroot + "/remote.php/dav/files/reader/Notes/ok.md"},
		{Href: "/nc2/remote.php/dav/files/reader/Notes/evil.md"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "SEARCH" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		data, _ := xml.Marshal(multistatus{Responses: entries})
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	c := newClient(srv.URL+webroot, "reader", "synthetic-password")
	files, err := c.search(t.Context(), "reader", "notes")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("got %d files, want only the boundary-matched file: %+v", len(files), files)
	}
	if want := "/remote.php/dav/files/reader/Notes/ok.md"; files[0].Href != want {
		t.Fatalf("href = %q, want %q", files[0].Href, want)
	}
}

// Encoding/xml must escape the scope and literal inside searchXML; special characters must survive
// a decode round trip rather than break out of the XML elements.
func TestSearchXMLEscapesScopeAndQuery(t *testing.T) {
	scope := `/files/alice<>&"'`
	query := `a<b>&c"d'e`
	data := searchXML(scope, query)
	if !bytes.Contains(data, []byte("&lt;")) || !bytes.Contains(data, []byte("&amp;")) {
		t.Fatalf("searchXML did not escape XML special characters:\n%s", data)
	}
	// Decode tokens (prefix/namespace agnostic) to prove the document is well-formed and the text
	// round-trips instead of breaking out of the <d:href>/<d:literal> elements.
	var href, literal string
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("searchXML output is not well-formed: %v\n%s", err, data)
		}
		start, ok := tok.(xml.StartElement)
		if !ok || (start.Name.Local != "href" && start.Name.Local != "literal") {
			continue
		}
		text, err := dec.Token()
		if err != nil {
			t.Fatalf("read %s text: %v", start.Name.Local, err)
		}
		if chars, ok := text.(xml.CharData); ok {
			if start.Name.Local == "href" {
				href = string(chars)
			} else {
				literal = string(chars)
			}
		}
	}
	if href != scope {
		t.Fatalf("scope round trip = %q, want %q", href, scope)
	}
	if literal != "%"+query+"%" {
		t.Fatalf("query round trip = %q, want %q", literal, "%"+query+"%")
	}
}

// Dotted and email-style accounts pass through the search flow and are reflected in the XML scope.
func TestSearchAcceptsDottedAndEmailUsername(t *testing.T) {
	for _, username := range []string{"alice.smith", "user@example.com"} {
		t.Run(username, func(t *testing.T) {
			var mu sync.Mutex
			var bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, string(body))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusMultiStatus)
				data, _ := xml.Marshal(multistatus{Responses: []fileEntry{{
					Href:        "/remote.php/dav/files/" + username + "/Notes/one.md",
					ContentType: "text/markdown",
				}}})
				_, _ = w.Write(data)
			}))
			defer srv.Close()

			c := newClient(srv.URL, username, "synthetic-password")
			files, err := c.search(t.Context(), username, "notes")
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != 1 {
				t.Fatalf("got %d files, want 1", len(files))
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 1 || !strings.Contains(bodies[0], "<d:href>/files/"+username+"</d:href>") {
				t.Fatalf("search scope missing for %q: %v", username, bodies)
			}
		})
	}
}
