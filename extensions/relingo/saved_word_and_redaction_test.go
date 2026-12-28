package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func pickKnownDevword(t *testing.T) (string, gloss) {
	t.Helper()
	var keys []string
	for w := range devwords {
		keys = append(keys, w)
	}
	sort.Strings(keys)
	for _, w := range keys {
		if _, _, nonRemember := lexicon.lookup(w, false); nonRemember {
			continue
		}
		if lem, g, ok := lexicon.lookup(w, true); ok {
			return lem, g
		}
	}
	t.Fatal("no devword present in embedded lexicon")
	return "", gloss{}
}

func TestSavedDevwordOpensPopupInPageAndPreview(t *testing.T) {
	lem, g := pickKnownDevword(t)

	a := newApp(t.Logf)
	a.tr = concurrentTranslator{}
	st := a.currentStore()
	st.setMode(modeVocabulary)

	// Unsaved devword must remain rejected by both UI action and preview popup.
	resUnsaved, err := a.action(context.Background(), uiReq("word:"+lem, "zh-Hans", 6, nil, pageState{}))
	if err != nil {
		t.Fatal(err)
	}
	var unsavedState pageState
	_ = json.Unmarshal([]byte(resUnsaved.View.State), &unsavedState)
	if unsavedState.Word != "" {
		t.Fatalf("unsaved devword %q opened page state: %q", lem, unsavedState.Word)
	}
	recUnsaved := httptest.NewRecorder()
	a.previewHandler().ServeHTTP(recUnsaved, httptest.NewRequest(http.MethodGet, "/?word="+lem, nil))
	if strings.Contains(recUnsaved.Body.String(), `class="tw-pop"`) {
		t.Fatalf("unsaved devword %q opened preview popup", lem)
	}

	// Once saved, clicking the underlined word must open its gloss in BOTH Persona UI and preview.
	st.save(lem, g.text("zh-Hans"))

	resSaved, err := a.action(context.Background(), uiReq("word:"+lem, "zh-Hans", 6, nil, pageState{}))
	if err != nil {
		t.Fatal(err)
	}
	var savedState pageState
	_ = json.Unmarshal([]byte(resSaved.View.State), &savedState)
	if savedState.Word != lem {
		t.Fatalf("saved devword %q action state.Word = %q, want %q", lem, savedState.Word, lem)
	}

	recSaved := httptest.NewRecorder()
	a.previewHandler().ServeHTTP(recSaved, httptest.NewRequest(http.MethodGet, "/?word="+lem, nil))
	if !strings.Contains(recSaved.Body.String(), `class="tw-pop"`) || !strings.Contains(recSaved.Body.String(), lem) {
		t.Fatalf("saved devword %q failed to open preview popup", lem)
	}
}

func TestOneLineRedactsProxyCredentialsAndAuthHeaders(t *testing.T) {
	cases := []struct {
		name   string
		err    string
		secret string
	}{
		{
			name:   "http proxy url with at password",
			err:    `Get "https://api.mymemory.translated.net/get": proxyconnect tcp: dial tcp http://alice:p@ssSecret@proxy.example:8080: i/o timeout`,
			secret: "ssSecret",
		},
		{
			name:   "socks5 proxy url",
			err:    `socks5://user:topSecret99@proxy.example:1080 connection refused`,
			secret: "topSecret99",
		},
		{
			name:   "proxy-authorization header",
			err:    `Proxy-Authorization: Basic dXNlcjpzZWNyZXQ= rejected`,
			secret: "dXNlcjpzZWNyZXQ=",
		},
		{
			name:   "authorization bearer header",
			err:    `Authorization: Bearer tok_secret_12345 failed`,
			secret: "tok_secret_12345",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := oneLine(errors.New(tc.err))
			if strings.Contains(got, tc.secret) {
				t.Fatalf("oneLine(%q) leaked %q -> %q", tc.err, tc.secret, got)
			}
		})
	}
}

func TestSavedLookupParityAndOneLineRedactionProperty(t *testing.T) {
	var hiddenWords []string
	for w := range devwords {
		if _, _, ok := lexicon.lookup(w, false); ok {
			continue
		}
		if lem, _, ok := lexicon.lookup(w, true); ok {
			if _, _, lemVisible := lexicon.lookup(lem, false); !lemVisible {
				hiddenWords = append(hiddenWords, lem)
			}
		}
	}
	sort.Strings(hiddenWords)
	if len(hiddenWords) == 0 {
		t.Fatal("expected hidden devwords in lexicon")
	}

	rapid.Check(t, func(rt *rapid.T) {
		lem := hiddenWords[rapid.IntRange(0, len(hiddenWords)-1).Draw(rt, "wordIdx")]
		isSaved := rapid.Bool().Draw(rt, "isSaved")

		a := newApp(func(string, ...any) {})
		a.tr = concurrentTranslator{}
		st := a.currentStore()
		st.setMode(modeVocabulary)
		if isSaved {
			_, g, _ := lexicon.lookup(lem, true)
			st.save(lem, g.text("zh-Hans"))
		}

		// Parity across lookupWord, Persona UI word action, and preview GET /?word=...
		lk, err := a.lookupWord(context.Background(), lookupParams{Word: lem, UILang: "zh-Hans"})
		if err != nil {
			rt.Fatal(err)
		}
		if lk.Found != isSaved {
			rt.Fatalf("lookupWord(%q) found=%v, want %v", lem, lk.Found, isSaved)
		}

		res, err := a.action(context.Background(), uiReq("word:"+lem, "zh-Hans", 6, nil, pageState{}))
		if err != nil {
			rt.Fatal(err)
		}
		var ps pageState
		_ = json.Unmarshal([]byte(res.View.State), &ps)
		if (ps.Word == lem) != isSaved {
			rt.Fatalf("page action word:%s state.Word=%q, want saved=%v", lem, ps.Word, isSaved)
		}

		rec := httptest.NewRecorder()
		a.previewHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?word="+lem, nil))
		hasPop := strings.Contains(rec.Body.String(), `class="tw-pop"`)
		if hasPop != isSaved {
			rt.Fatalf("preview /?word=%s popup=%v, want saved=%v", lem, hasPop, isSaved)
		}

		// Proxy URL password redaction property.
		scheme := rapid.SampledFrom([]string{"http", "https", "socks5", "socks5h"}).Draw(rt, "scheme")
		p1 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p1")
		p2 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p2")
		got := oneLine(errors.New("dial " + scheme + "://usr:" + p1 + "@" + p2 + "@proxy.example:8080/err"))
		if strings.Contains(got, p1) || strings.Contains(got, p2) {
			rt.Fatalf("oneLine leaked proxy password: %q", got)
		}
	})
}
