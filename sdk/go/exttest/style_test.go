package exttest

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const styleTestManifest = `{
	"manifest_version": 1,
	"id": "style-fixture",
	"name": "Style Fixture",
	"version": "1.0.0",
	"engines": {"extension_protocol": 1},
	"runtime": {"command": "bin/style-fixture"},
	"permissions": {"hub": ["style.read"]},
	"contributes": {
		"ui": [{"id": "cards", "title": "Cards", "placement": "extension_page"}]
	}
}`

func startStyleHost(t *testing.T, adjust func(*wire.InitializeParams)) (*Host, *ext.Hub) {
	t.Helper()
	var once sync.Once
	hubCh := make(chan *ext.Hub, 1)
	prog := ext.Program{
		ID:       "style-fixture",
		Version:  "1.0.0",
		Manifest: []byte(styleTestManifest),
		UI: map[string]ext.Page{
			"cards": {
				Render: func(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
					once.Do(func() { hubCh <- r.Hub })
					return &wire.View{
						Title:    "Cards",
						Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: "ok"}}}},
					}, nil
				},
			},
		},
	}
	host := StartWith(t, []byte(styleTestManifest), Serve(t, prog), adjust)
	var raw json.RawMessage
	if err := host.Call("ui.render", wire.UIParams{
		Contribution: "cards",
		Placement:    wire.PlacementExtensionPage,
		Size:         wire.SizeFull,
		UIVersion:    uiVersion,
		TZ:           "UTC",
		Locale:       "en",
		Platform:     wire.PlatformWeb,
	}, &raw); err != nil {
		t.Fatalf("bootstrap ui.render: %v", err)
	}
	return host, <-hubCh
}

func TestStyleCurrentDefaultAndOverride(t *testing.T) {
	ctx := context.Background()
	host, extHub := startStyleHost(t, nil)

	var raw json.RawMessage
	if err := extHub.Call(ctx, "style.current", wire.StyleCurrentQuery{}, &raw); err != nil {
		t.Fatalf("default style.current: %v", err)
	}
	if err := wire.ValidateResult("style.current", raw); err != nil {
		t.Fatalf("default style.current schema validation: %v (raw=%s)", err, string(raw))
	}
	var set wire.StyleSet
	if err := json.Unmarshal(raw, &set); err != nil {
		t.Fatalf("decode default style.current: %v", err)
	}
	if set.Revision != 0 || set.Cards == nil || len(set.Cards) != 0 || set.Bindings == nil || len(set.Bindings) != 0 || !set.At.IsZero() {
		t.Fatalf("default style.current = %+v (raw=%s), want empty revision-0 set with non-nil slices", set, string(raw))
	}
	if problems := host.h.takeProblems(); len(problems) != 0 {
		t.Fatalf("unexpected host problems after default style.current: %v", problems)
	}

	var wireErr *ext.Error
	err := extHub.Call(ctx, "style.current", wire.StyleCurrentQuery{Revision: 3}, &set)
	if !errors.As(err, &wireErr) || wireErr.Code != wire.StyleErrorCodeNotFound {
		t.Fatalf("default style.current(revision=3) = %#v, want code %q", err, wire.StyleErrorCodeNotFound)
	}
	if problems := host.h.takeProblems(); len(problems) != 0 {
		t.Fatalf("unexpected host problems after style.current not_found: %v", problems)
	}

	var observedRevision int64 = -1
	customSet := wire.StyleSet{
		Revision: 2,
		Cards: []wire.StyleCard{{
			ID:      "tc_0000000000000001",
			Version: 1,
			Name:    "Concise",
			Rules:   "- Keep replies brief.",
			Source:  wire.StyleCardSourceHandWritten,
		}},
		Bindings: []wire.StyleBinding{{
			Audience: wire.StyleAudienceOwner,
			Card:     "tc_0000000000000001",
		}},
	}
	host.Answer("style.current", func(params json.RawMessage) (any, error) {
		var q wire.StyleCurrentQuery
		if err := json.Unmarshal(params, &q); err != nil {
			return nil, err
		}
		observedRevision = q.Revision
		return customSet, nil
	})

	var overridden wire.StyleSet
	if err := extHub.Call(ctx, "style.current", wire.StyleCurrentQuery{Revision: 2}, &overridden); err != nil {
		t.Fatalf("overridden style.current: %v", err)
	}
	if observedRevision != 2 || overridden.Revision != 2 || len(overridden.Cards) != 1 || overridden.Cards[0].Name != "Concise" || len(overridden.Bindings) != 1 {
		t.Fatalf("overridden style.current = %+v (observedRevision=%d), want custom revision-2 set", overridden, observedRevision)
	}
	if problems := host.h.takeProblems(); len(problems) != 0 {
		t.Fatalf("unexpected host problems after custom style.current: %v", problems)
	}
}

func TestStyleResolveDefaultAndOverride(t *testing.T) {
	ctx := context.Background()
	host, extHub := startStyleHost(t, nil)

	intPtr := func(v int) *int { return &v }
	cases := []struct {
		name        string
		place       wire.StylePlace
		wantSpeaker wire.StyleSpeaker
		wantSetting wire.StyleSetting
	}{
		{
			name:        "owner_briefing",
			place:       wire.StylePlace{Surface: wire.StyleSurfaceBriefing, Audience: wire.StyleAudienceOwner},
			wantSpeaker: wire.StyleSpeakerPersonaToOwner,
		},
		{
			name:        "owner_ignores_explicit_setting",
			place:       wire.StylePlace{Surface: wire.StyleSurfaceMainChat, Audience: wire.StyleAudienceOwner, Setting: wire.StyleSettingFamiliar},
			wantSpeaker: wire.StyleSpeakerPersonaToOwner,
		},
		{
			name:        "agent_ignores_explicit_setting",
			place:       wire.StylePlace{Surface: wire.StyleSurfacePush, Audience: wire.StyleAudienceAgent, Setting: wire.StyleSettingLargeGroup},
			wantSpeaker: wire.StyleSpeakerPersonaToOwner,
		},
		{
			name: "group_internal_small_frequent_is_familiar",
			place: wire.StylePlace{
				Surface:  wire.StyleSurfaceInboxDraft,
				Audience: wire.StyleAudienceGroup,
				Signals: &wire.StyleSignals{
					Chat:      wire.StyleChatShapeGroup,
					Members:   intPtr(10),
					OwnerDays: intPtr(3),
					Reach:     wire.StyleReachInternal,
				},
			},
			wantSpeaker: wire.StyleSpeakerAsOwner,
			wantSetting: wire.StyleSettingFamiliar,
		},
		{
			name: "group_internal_large_is_large_group",
			place: wire.StylePlace{
				Surface:  wire.StyleSurfaceChannelReply,
				Audience: wire.StyleAudienceGroup,
				Signals: &wire.StyleSignals{
					Chat:      wire.StyleChatShapeGroup,
					Members:   intPtr(11),
					OwnerDays: intPtr(10),
					Reach:     wire.StyleReachInternal,
				},
			},
			wantSpeaker: wire.StyleSpeakerAsOwner,
			wantSetting: wire.StyleSettingLargeGroup,
		},
		{
			name: "contact_unknown_reach_is_public_professional",
			place: wire.StylePlace{
				Surface:  wire.StyleSurfaceToneAdapt,
				Audience: wire.StyleAudienceContact,
				Signals: &wire.StyleSignals{
					Chat:      wire.StyleChatShapeDirect,
					OwnerDays: intPtr(10),
				},
			},
			wantSpeaker: wire.StyleSpeakerAsOwner,
			wantSetting: wire.StyleSettingPublicProfessional,
		},
		{
			name: "contact_explicit_setting_preserved",
			place: wire.StylePlace{
				Surface:  wire.StyleSurfaceInboxDraft,
				Audience: wire.StyleAudienceContact,
				Setting:  wire.StyleSettingFamiliar,
			},
			wantSpeaker: wire.StyleSpeakerAsOwner,
			wantSetting: wire.StyleSettingFamiliar,
		},
		{
			name:        "absent_audience_without_setting",
			place:       wire.StylePlace{Surface: wire.StyleSurfaceVoice},
			wantSpeaker: wire.StyleSpeakerPersonaToOwner,
		},
		{
			name:        "absent_audience_with_setting",
			place:       wire.StylePlace{Surface: wire.StyleSurfaceInboxDraft, Setting: wire.StyleSettingLargeGroup},
			wantSpeaker: wire.StyleSpeakerAsOwner,
			wantSetting: wire.StyleSettingLargeGroup,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw json.RawMessage
			if err := extHub.Call(ctx, "style.resolve", tc.place, &raw); err != nil {
				t.Fatalf("default style.resolve: %v", err)
			}
			if err := wire.ValidateResult("style.resolve", raw); err != nil {
				t.Fatalf("default style.resolve schema validation: %v (raw=%s)", err, string(raw))
			}
			var got wire.StyleResolution
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("decode default style.resolve: %v", err)
			}
			if got.Revision != 0 || got.Surface != string(tc.place.Surface) || got.Speaker != string(tc.wantSpeaker) ||
				got.Audience != tc.place.Audience || got.Setting != tc.wantSetting || got.Level != wire.StyleLevelNone || got.Card != nil {
				t.Fatalf("default style.resolve = %+v, want revision=0 surface=%s speaker=%s audience=%s setting=%s level=none",
					got, tc.place.Surface, tc.wantSpeaker, tc.place.Audience, tc.wantSetting)
			}
			if problems := host.h.takeProblems(); len(problems) != 0 {
				t.Fatalf("unexpected host problems after default style.resolve: %v", problems)
			}
		})
	}

	host.Answer("style.resolve", func(params json.RawMessage) (any, error) {
		var p wire.StylePlace
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return wire.StyleResolution{
			Revision:      4,
			Surface:       string(p.Surface),
			Speaker:       string(wire.StyleSpeakerPersonaToOwner),
			Audience:      p.Audience,
			Level:         wire.StyleLevelAudience,
			AssistantName: "Nova",
		}, nil
	})

	var overridden wire.StyleResolution
	if err := extHub.Call(ctx, "style.resolve", wire.StylePlace{Surface: wire.StyleSurfaceBriefing, Audience: wire.StyleAudienceOwner}, &overridden); err != nil {
		t.Fatalf("overridden style.resolve: %v", err)
	}
	if overridden.Revision != 4 || overridden.Level != wire.StyleLevelAudience || overridden.AssistantName != "Nova" {
		t.Fatalf("overridden style.resolve = %+v, want custom revision-4 resolution", overridden)
	}
	if problems := host.h.takeProblems(); len(problems) != 0 {
		t.Fatalf("unexpected host problems after custom style.resolve: %v", problems)
	}
}

func TestStyleDefaultValidationErrors(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage("null"), json.RawMessage("{}"), json.RawMessage(`{"revision":0}`)} {
		res, err := defaultStyleCurrent(raw)
		if err != nil {
			t.Fatalf("defaultStyleCurrent(%s) error = %v", string(raw), err)
		}
		set, ok := res.(wire.StyleSet)
		if !ok || set.Revision != 0 || set.Cards == nil || set.Bindings == nil {
			t.Fatalf("defaultStyleCurrent(%s) = %#v, want empty wire.StyleSet", string(raw), res)
		}
	}

	for _, tc := range []struct {
		name     string
		fn       func(json.RawMessage) (any, error)
		raw      string
		wantCode string
	}{
		{"current_negative_revision", defaultStyleCurrent, `{"revision":-1}`, wire.StyleErrorCodeToneInvalid},
		{"current_missing_revision", defaultStyleCurrent, `{"revision":7}`, wire.StyleErrorCodeNotFound},
		{"current_unknown_field", defaultStyleCurrent, `{"bogus":1}`, "invalid_params"},
		{"current_trailing_value", defaultStyleCurrent, `{}{}`, "invalid_params"},
		{"current_non_object", defaultStyleCurrent, `[]`, "invalid_params"},
		{"resolve_missing_surface", defaultStyleResolve, `{}`, wire.StyleErrorCodeToneInvalid},
		{"resolve_unknown_surface", defaultStyleResolve, `{"surface":"supervision"}`, wire.StyleErrorCodeToneInvalid},
		{"resolve_unknown_audience", defaultStyleResolve, `{"surface":"main_chat","audience":"bot"}`, wire.StyleErrorCodeToneInvalid},
		{"resolve_unknown_setting", defaultStyleResolve, `{"surface":"inbox_draft","setting":"casual"}`, wire.StyleErrorCodeToneInvalid},
		{"resolve_unknown_lang", defaultStyleResolve, `{"surface":"main_chat","lang":"fr"}`, wire.StyleErrorCodeToneInvalid},
		{"resolve_unknown_chat", defaultStyleResolve, `{"surface":"inbox_draft","signals":{"chat":"forum"}}`, wire.StyleErrorCodeToneInvalid},
		{"resolve_unknown_reach", defaultStyleResolve, `{"surface":"inbox_draft","signals":{"reach":"private"}}`, wire.StyleErrorCodeToneInvalid},
		{"resolve_negative_members", defaultStyleResolve, `{"surface":"inbox_draft","signals":{"members":-1}}`, wire.StyleErrorCodeToneInvalid},
		{"resolve_unknown_field", defaultStyleResolve, `{"surface":"main_chat","bogus":1}`, "invalid_params"},
		{"resolve_trailing_value", defaultStyleResolve, `{"surface":"main_chat"}{}`, "invalid_params"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.fn(json.RawMessage(tc.raw))
			var wireErr *ext.Error
			if !errors.As(err, &wireErr) || wireErr.Code != tc.wantCode {
				t.Fatalf("%s(%s) = %#v, want code %q", tc.name, tc.raw, err, tc.wantCode)
			}
		})
	}
}

func TestStyleDefaultsRespectPermissionGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("no_grant_denies_both", func(t *testing.T) {
		_, extHub := startStyleHost(t, func(p *wire.InitializeParams) {
			p.Granted = wire.Permissions{}
		})
		var wireErr *ext.Error
		if err := extHub.Call(ctx, "style.current", wire.StyleCurrentQuery{}, nil); !errors.As(err, &wireErr) || wireErr.Code != wire.ErrorCodePermissionDenied {
			t.Fatalf("style.current without style.read = %#v, want permission_denied", err)
		}
		wireErr = nil
		if err := extHub.Call(ctx, "style.resolve", wire.StylePlace{Surface: wire.StyleSurfaceBriefing}, nil); !errors.As(err, &wireErr) || wireErr.Code != wire.ErrorCodePermissionDenied {
			t.Fatalf("style.resolve without style.read = %#v, want permission_denied", err)
		}
	})

	t.Run("legacy_hub_api_allows_resolve_only", func(t *testing.T) {
		host, extHub := startStyleHost(t, func(p *wire.InitializeParams) {
			p.Granted = wire.Permissions{HubAPI: true}
		})
		var wireErr *ext.Error
		if err := extHub.Call(ctx, "style.current", wire.StyleCurrentQuery{}, nil); !errors.As(err, &wireErr) || wireErr.Code != wire.ErrorCodePermissionDenied {
			t.Fatalf("style.current with legacy hub_api = %#v, want permission_denied", err)
		}
		var res wire.StyleResolution
		if err := extHub.Call(ctx, "style.resolve", wire.StylePlace{Surface: wire.StyleSurfaceBriefing, Audience: wire.StyleAudienceOwner}, &res); err != nil {
			t.Fatalf("style.resolve with legacy hub_api = %v, want default resolution", err)
		}
		if res.Revision != 0 || res.Level != wire.StyleLevelNone || res.Speaker != string(wire.StyleSpeakerPersonaToOwner) {
			t.Fatalf("style.resolve with legacy hub_api = %+v", res)
		}
		if problems := host.h.takeProblems(); len(problems) != 0 {
			t.Fatalf("unexpected host problems: %v", problems)
		}
	})
}

func TestCheckPassesWithDefaultStyleReadCalls(t *testing.T) {
	var renderCalls atomic.Int32
	prog := ext.Program{
		ID:       "style-fixture",
		Version:  "1.0.0",
		Manifest: []byte(styleTestManifest),
		UI: map[string]ext.Page{
			"cards": {
				Render: func(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
					renderCalls.Add(1)
					var set wire.StyleSet
					if err := r.Hub.Call(ctx, "style.current", wire.StyleCurrentQuery{}, &set); err != nil {
						return nil, err
					}
					var res wire.StyleResolution
					if err := r.Hub.Call(ctx, "style.resolve", wire.StylePlace{
						Surface:  wire.StyleSurfaceMainChat,
						Audience: wire.StyleAudienceOwner,
					}, &res); err != nil {
						return nil, err
					}
					return &wire.View{
						Title: "Cards",
						Sections: []wire.Section{{
							Items: []wire.Component{{Type: wire.ComponentText, Text: string(res.Level)}},
						}},
					}, nil
				},
			},
		},
	}

	rec := &tbRecorder{TB: t}
	Check(rec, []byte(styleTestManifest), Serve(t, prog))
	if len(rec.errors) != 0 {
		t.Fatalf("Check reported unexpected schema problems: %v", rec.errors)
	}
	if n := renderCalls.Load(); n < 2 {
		t.Fatalf("expected Check to render page for current and previous UI versions, got %d calls", n)
	}
}
