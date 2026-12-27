package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func TestInMemorySearch(t *testing.T) {
	service, store, version := populated(t)
	original := bytes.Clone(store.payload)
	for query, count := range map[string]int{
		"": 4, "WEEKend": 1, "favor": 1, "  test HOME ": 1, "甲省": 2, "乙市": 2, "丙区": 2,
		"5678": 2, "000****5678": 2, "00012345678": 0, "示例路": 0, "absent": 0,
	} {
		result, err := service.Search(query, ChannelChat)
		if err != nil || result.Version != version || len(result.Hits) != count {
			t.Fatalf("%q: %+v, %v", query, result, err)
		}
		if count > 1 && (!result.Hits[0].Pinned || result.Hits[0].ProfileID != "delivery") {
			t.Errorf("pinned profile not first: %+v", result)
		}
		encoded, err := json.Marshal(result)
		if err != nil || bytes.Contains(encoded, []byte("00012345678")) || bytes.Contains(encoded, []byte("示例路")) || bytes.Contains(encoded, []byte("Sample")) || bytes.Contains(encoded, []byte("Weekend")) {
			t.Fatalf("search leaked data: %s, %v", encoded, err)
		}
	}
	result, err := service.Search("Weekend", ChannelOwnerUI)
	if err != nil || len(result.Hits) != 1 || result.Hits[0].Title != "Home" {
		t.Fatal("owner locator missing", err)
	}
	if _, err := service.Search("", "unknown"); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if !bytes.Equal(store.payload, original) || store.version != version {
		t.Fatal("search must not persist an index or change the version")
	}
}

func TestSearchExcludesSecretValuesAndProbes(t *testing.T) {
	service, _, version := populated(t)
	for _, change := range []SensitivityChange{{RecordID: "phone", Level: L3}, {RecordID: "home", FieldKey: "city", Level: L3}} {
		var err error
		version, err = service.SetSensitivity(ActorOwnerUI, version, change)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{"5678", "000****5678", "乙市", "test phone"} {
		got, err := service.Search(query, ChannelChat)
		if err != nil || len(got.Hits) != 0 {
			t.Fatalf("secret probe %q: %+v, %v", query, got, err)
		}
	}
	got, err := service.Search("favorite", ChannelChat)
	if err != nil || len(got.Hits) != 1 || bytes.Contains([]byte(got.Hits[0].Summary), []byte("5678")) {
		t.Fatalf("mixed profile: %+v, %v", got, err)
	}
	got, err = service.Search("5678", ChannelOwnerUI)
	if err != nil || len(got.Hits) != 2 || !bytes.Contains([]byte(got.Hits[0].Summary), []byte("000****5678")) {
		t.Fatalf("masked owner lookup: %+v, %v", got, err)
	}
}

func TestSearchOmitsSecretNumbersFromMixedRecords(t *testing.T) {
	service, _, version := populated(t)
	for _, record := range []Record{
		{ID: "card", SubjectID: "self", Title: "Card", TemplateID: "bank_card", Fields: map[string]string{"bank": "Bank", "card_number": "000000009876"}},
		{ID: "doc", SubjectID: "self", Title: "Passport", TemplateID: "document", Fields: map[string]string{"doc_type": "护照", "doc_number": "ABCD9876"}},
	} {
		version = save(t, service, version, Change{Record: &record})
	}
	for _, query := range []string{"9876", "****9876", "ABCD9876", "000000009876"} {
		if result, err := service.Search(query, ChannelChat); err != nil || len(result.Hits) != 0 {
			t.Fatalf("secret number matched in chat: %v", err)
		}
	}
	result, err := service.Search("9876", ChannelOwnerUI)
	if err != nil || len(result.Hits) != 2 {
		t.Fatalf("expected two masked owner matches: %v", err)
	}
	for _, hit := range result.Hits {
		if !bytes.Contains([]byte(hit.Summary), []byte("****9876")) {
			t.Fatal("missing masked number")
		}
	}
}

func TestSearchRedactsSecretTitlesAliasesTagsAndRaisedL1Fields(t *testing.T) {
	service, _, version := populated(t)
	doc := Record{
		ID: "doc_secret_meta", SubjectID: "self", TemplateID: "document",
		Title: "Passport doc-8765", Alias: "DOC-8765", Tags: []string{"DOC-8765", "travel"},
		Fields: map[string]string{"doc_type": "Passport", "doc_number": "DOC-8765"},
	}
	version = save(t, service, version, Change{Record: &doc})
	card := Record{
		ID: "card_for_profile", SubjectID: "self", TemplateID: "bank_card", Title: "Bank",
		Fields: map[string]string{"bank": "Pine", "card_number": "622200009999"},
	}
	version = save(t, service, version, Change{Record: &card})
	prof := Profile{
		ID: "prof_secret_meta", Title: "Pay 622200009999", Alias: "622200009999", Tags: []string{"622200009999", "payroll"},
		Slots: map[string]Binding{
			"bank":        {RecordID: "card_for_profile", FieldKey: "bank"},
			"card_number": {RecordID: "card_for_profile", FieldKey: "card_number"},
		},
	}
	version = save(t, service, version, Change{Profile: &prof})
	health := Record{
		ID: "health_short_l3", SubjectID: "self", TemplateID: "emergency_health", Title: "Health",
		Fields: map[string]string{"blood_type": "A", "emergency_contact_name": "Helper"},
	}
	version = save(t, service, version, Change{Record: &health})
	ident := Record{
		ID: "raised_l1", SubjectID: "self", TemplateID: "identity", Title: "Raised",
		Fields: map[string]string{"name": "李小明", "display_name": "私密称呼", "alias": "私密别名"},
	}
	version = save(t, service, version, Change{Record: &ident})
	for _, fieldKey := range []string{"display_name", "alias"} {
		var err error
		version, err = service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: "raised_l1", FieldKey: fieldKey, Level: L2})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Chat must not match L3 values repeated in title/alias/tags or L1-default fields raised to L2.
	for _, probe := range []string{"DOC-8765", "doc-8765", "8765", "622200009999", "9999", "私密称呼", "私密别名"} {
		got, err := service.Search(probe, ChannelChat)
		if err != nil || len(got.Hits) != 0 {
			t.Fatalf("chat probe %q leaked hit: %+v, %v", probe, got, err)
		}
	}

	// Safe non-secret tags still match in chat without leaking the secret.
	for _, query := range []string{"travel", "payroll"} {
		got, err := service.Search(query, ChannelChat)
		if err != nil || len(got.Hits) != 1 {
			t.Fatalf("safe tag %q: %+v, %v", query, got, err)
		}
		encoded, _ := json.Marshal(got)
		if bytes.Contains(encoded, []byte("DOC-8765")) || bytes.Contains(encoded, []byte("622200009999")) {
			t.Fatalf("safe tag %q leaked secret: %s", query, encoded)
		}
	}

	// Unrevealed Owner UI search must redact titles containing L3 secrets.
	ownerHits, err := service.Search("8765", ChannelOwnerUI)
	if err != nil || len(ownerHits.Hits) != 1 || ownerHits.Hits[0].Title != "****" {
		t.Fatalf("owner search leaked L3 title: %+v, %v", ownerHits, err)
	}
	profHits, err := service.Search("9999", ChannelOwnerUI)
	if err != nil || len(profHits.Hits) != 2 {
		t.Fatalf("owner profile search: %+v, %v", profHits, err)
	}
	for _, hit := range profHits.Hits {
		if hit.ProfileID == "prof_secret_meta" && hit.Title != "****" {
			t.Fatalf("owner profile search leaked L3 title: %+v", hit)
		}
	}

	// Unrevealed InspectOwner must redact L3 title/alias/tags on both records and profiles,
	// without false-positiving a 1-rune L3 blood_type "A" against title "Health".
	masked, err := service.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range masked.Records {
		switch rec.ID {
		case "doc_secret_meta":
			if rec.Title != "****" || rec.Alias != "" || len(rec.Tags) != 1 || rec.Tags[0] != "travel" {
				t.Fatalf("unrevealed record leaked L3 metadata: %+v", rec)
			}
		case "health_short_l3":
			if rec.Title != "Health" {
				t.Fatalf("short L3 value falsely redacted title: %q", rec.Title)
			}
		}
	}
	for _, p := range masked.Profiles {
		if p.ID == "prof_secret_meta" && (p.Title != "****" || p.Alias != "" || len(p.Tags) != 1 || p.Tags[0] != "payroll") {
			t.Fatalf("unrevealed profile leaked L3 metadata: %+v", p)
		}
	}

	// Verified reveal preserves original metadata for editing.
	revealed, err := service.InspectOwner(ActorOwnerUI, ownerView)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range revealed.Records {
		if rec.ID == "doc_secret_meta" && (rec.Title != "Passport doc-8765" || rec.Alias != "DOC-8765" || len(rec.Tags) != 2) {
			t.Fatalf("revealed record lost metadata: %+v", rec)
		}
	}
}
