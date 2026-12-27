package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const mappingQuotas = `{"data":[
	{"kind":"subscription","provider":"claude","user":"one@example.invalid","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"5 hours","used":10}]},
	{"kind":"subscription","provider":"my-remote/claude","user":"one@example.invalid","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"5 hours","used":20}]},
	{"kind":"subscription","provider":"My-Remote/Codex","user":"two@example.invalid","from":"my-remote","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"7 days","used":30}]},
	{"kind":"subscription","provider":"agy","user":"three@example.invalid","readAt":"2026-12-20T10:00:00Z","windows":[{"name":"7 days","used":40}]}
]}`

// Account IDs that version 0.1.1, before mappings existed, gave mappingQuotas with an all-zero secret and scope "scope".
const (
	localClaudeID  = "2e147a116ea8726aeb9221d78832a494"
	remoteClaudeID = "2b73961024bac112edae5a885d691da2"
	remoteCodexID  = "56fc8273b9c9a82dcc2877b99d6e51b8"
	antigravityID  = "0887ad191abd508b54c4a4980d16d913"
)

func TestProviderMappings(t *testing.T) {
	type row struct{ provider, id string }
	toClaude := []providerMapping{{Magpie: "my-remote/claude", Persona: "claude"}}
	for _, tc := range []struct {
		name             string
		include, exclude []string
		mappings         []providerMapping
		want             []row
	}{
		{name: "no mapping keeps names and IDs", want: []row{
			{"antigravity", antigravityID}, {"claude", localClaudeID}, {"my-remote-claude", remoteClaudeID}, {"my-remote-codex", remoteCodexID}}},
		{name: "no mapping keeps inclusion", include: []string{"my-remote-claude", "agy"}, want: []row{
			{"antigravity", antigravityID}, {"my-remote-claude", remoteClaudeID}}},
		{name: "no mapping keeps exclusion", exclude: []string{"my-remote-claude"}, want: []row{
			{"antigravity", antigravityID}, {"claude", localClaudeID}, {"my-remote-codex", remoteCodexID}}},
		{name: "two sources on one name stay two accounts", mappings: toClaude, want: []row{
			{"antigravity", antigravityID}, {"claude", remoteClaudeID}, {"claude", localClaudeID}, {"my-remote-codex", remoteCodexID}}},
		{name: "exact identifier only", mappings: []providerMapping{
			{Magpie: "my-remote-claude", Persona: "claude"}, // the normalized name is not Magpie's identifier
			{Magpie: "my-remote/codex", Persona: "codex"},   // nor is another letter case
			{Magpie: "my-remote", Persona: "codex"},         // nor the gateway in "from"
			{Magpie: "my-remote/*", Persona: "codex"},
		}, want: []row{
			{"antigravity", antigravityID}, {"claude", localClaudeID}, {"my-remote-claude", remoteClaudeID}, {"my-remote-codex", remoteCodexID}}},
		{name: "exact mixed-case identifier", mappings: []providerMapping{{Magpie: "My-Remote/Codex", Persona: "codex"}}, want: []row{
			{"antigravity", antigravityID}, {"claude", localClaudeID}, {"codex", remoteCodexID}, {"my-remote-claude", remoteClaudeID}}},
		{name: "inclusion reads the name before mapping", include: []string{"claude"}, mappings: toClaude, want: []row{
			{"claude", localClaudeID}}},
		{name: "exclusion reads the name before mapping", exclude: []string{"claude"}, mappings: toClaude, want: []row{
			{"antigravity", antigravityID}, {"claude", remoteClaudeID}, {"my-remote-codex", remoteCodexID}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts, err := mapQuotas(mappingQuotas, make([]byte, 32), "scope", "en", buildMapOptions(tc.include, tc.exclude, tc.mappings, false))
			if err != nil {
				t.Fatal(err)
			}
			got := []row{}
			for _, a := range accounts {
				got = append(got, row{a.Provider, a.ID})
			}
			// Same-named accounts are ordered by ID.
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v\nwant %v", got, tc.want)
			}
		})
	}
}

func TestProviderMappingSetting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(mappingQuotas))
	}))
	defer srv.Close()
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program()), func(init *wire.InitializeParams) {
		init.Config = json.RawMessage(`{"local_address":"` + srv.URL + `","provider_mappings":[{"magpie_provider":"my-remote/claude","persona_provider":"claude"}]}`)
	})
	var result struct{ Accounts []account }
	if err := h.Call("usage.query", map[string]string{"contribution": "magpie", "lang": "en"}, &result); err != nil {
		t.Fatal(err)
	}
	var used []float64
	for _, a := range result.Accounts {
		if a.Provider == "claude" {
			used = append(used, a.Windows[0].Used)
		}
	}
	slices.Sort(used)
	if len(result.Accounts) != 4 || !slices.Equal(used, []float64{10, 20}) {
		t.Fatalf("the saved mapping was not applied: %+v", result.Accounts)
	}
}

func TestWindowsNotReadSinceReset(t *testing.T) {
	const unread = `"used":0,"notReadSince":"2026-12-20T09:00:00Z"`
	const noReading = "Subscription usage unavailable"
	for _, tc := range []struct {
		name, windows string
		listed        bool
		labels        []string
		notice        string
	}{
		{name: "some unread", windows: `{"name":"5 hours",` + unread + `},{"name":"7 days","used":30}`, listed: true, labels: []string{"7d"}},
		{name: "a read zero stays", windows: `{"name":"5 hours","used":0},{"name":"7 days",` + unread + `}`, listed: true, labels: []string{"5h"}},
		{name: "all unread", windows: `{"name":"5 hours",` + unread + `},{"name":"7 days",` + unread + `}`, listed: true, notice: noReading},
		{name: "all periodic windows unread", windows: `{"name":"5 hours",` + unread + `},{"name":"Credits","used":10}`, listed: true, notice: noReading},
		{name: "no periodic window", windows: `{"name":"Credits",` + unread + `},{"name":"Extra usage","used":10}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"data":[{"kind":"subscription","provider":"claude","user":"one@example.invalid","readAt":"2026-12-20T08:00:00Z","windows":[` + tc.windows + `]}]}`
			accounts, err := mapQuotas(body, make([]byte, 32), "scope", "en", mapOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.listed {
				if len(accounts) != 0 {
					t.Fatalf("listed an account without periodic windows: %+v", accounts)
				}
				return
			}
			if len(accounts) != 1 {
				t.Fatalf("got %d accounts, want 1", len(accounts))
			}
			var labels []string
			for _, w := range accounts[0].Windows {
				labels = append(labels, w.Label)
			}
			if !slices.Equal(labels, tc.labels) || accounts[0].Notice != tc.notice {
				t.Fatalf("windows %v notice %q, want %v %q", labels, accounts[0].Notice, tc.labels, tc.notice)
			}
		})
	}
}
