package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
)

func myCardFieldDisplay(t *testing.T, app *vaultApp, key string) (string, string) {
	t.Helper()
	raw := queryData(t, app, "overview", "{}")
	var o bundleOverview
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		t.Fatal(err)
	}
	if o.MyCard == nil {
		t.Fatal("overview missing my_card")
	}
	for _, f := range o.MyCard.Fields {
		if f.Key == key {
			return f.Display, raw
		}
	}
	return "", raw
}

// The web bundle derives the My Card headline from the name/display_name field
// display. Masked fields must still expose the public greeting (display name,
// alias, or salutation) so the primary screen never shows "****" as the title.
func TestBundleOverviewMyCardPublicNameDisplay(t *testing.T) {
	t.Run("alias", func(t *testing.T) {
		app := testBundle(t, seedSampleVault(t))
		got, raw := myCardFieldDisplay(t, app, "name")
		if got != "小示" {
			t.Fatalf("name display = %q, want public alias", got)
		}
		if strings.Contains(raw, "示例收件人") {
			t.Fatal("overview leaked the masked name")
		}
	})

	t.Run("salutation", func(t *testing.T) {
		app := testBundle(t, func(svc *vault.Service) {
			if _, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{Name: "示例收件人", Gender: "male"}); err != nil {
				t.Fatal(err)
			}
		})
		got, raw := myCardFieldDisplay(t, app, "name")
		if got != "示先生" {
			t.Fatalf("name display = %q, want public salutation", got)
		}
		if strings.Contains(raw, "示例收件人") {
			t.Fatal("overview leaked the masked name")
		}
	})

	t.Run("public display name wins", func(t *testing.T) {
		app := testBundle(t, func(svc *vault.Service) {
			if _, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{Name: "示例收件人", Gender: "male", DisplayName: "公开称呼"}); err != nil {
				t.Fatal(err)
			}
		})
		nameDisplay, _ := myCardFieldDisplay(t, app, "name")
		displayDisplay, raw := myCardFieldDisplay(t, app, "display_name")
		if nameDisplay != "公开称呼" || displayDisplay != "公开称呼" {
			t.Fatalf("name=%q display_name=%q, want public display name", nameDisplay, displayDisplay)
		}
		if strings.Contains(raw, "示例收件人") {
			t.Fatal("overview leaked the masked name")
		}
	})

	t.Run("secret name without public greeting", func(t *testing.T) {
		app := testBundle(t, func(svc *vault.Service) {
			version, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{Name: "示例收件人"})
			if err != nil {
				t.Fatal(err)
			}
			card, err := svc.MyCard()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SetSensitivity(vault.ActorOwnerUI, version, vault.SensitivityChange{
				RecordID: card.IdentityID, FieldKey: "name", Level: vault.L3,
			}); err != nil {
				t.Fatal(err)
			}
		})
		got, raw := myCardFieldDisplay(t, app, "name")
		if got != "****" {
			t.Fatalf("secret name display = %q, want full mask", got)
		}
		if strings.Contains(raw, "示例收件人") || strings.Contains(raw, "示先生") {
			t.Fatal("overview leaked the secret name or its salutation")
		}
	})

	t.Run("secret name with public display name", func(t *testing.T) {
		app := testBundle(t, func(svc *vault.Service) {
			version, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{Name: "示例收件人", DisplayName: "公开称呼"})
			if err != nil {
				t.Fatal(err)
			}
			card, err := svc.MyCard()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SetSensitivity(vault.ActorOwnerUI, version, vault.SensitivityChange{
				RecordID: card.IdentityID, FieldKey: "name", Level: vault.L3,
			}); err != nil {
				t.Fatal(err)
			}
		})
		got, raw := myCardFieldDisplay(t, app, "name")
		if got != "公开称呼" {
			t.Fatalf("name display = %q, want public display name", got)
		}
		if strings.Contains(raw, "示例收件人") {
			t.Fatal("overview leaked the secret name")
		}
	})
}

// Every My Card field display must remain a display string the privileged web
// bundle can render directly: no raw L2/L3 values, and a non-masked name when a
// public greeting exists.
func TestBundleOverviewMyCardFieldsNeverEmptyMaskWhenPublic(t *testing.T) {
	app := testBundle(t, func(svc *vault.Service) {
		if _, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{
			Name: "Example Person", Gender: "female", Phone: "00012345678", Email: "public@example.org",
		}); err != nil {
			t.Fatal(err)
		}
	})
	raw := queryData(t, app, "overview", "{}")
	var o bundleOverview
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		t.Fatal(err)
	}
	byKey := map[string]bundleField{}
	for _, f := range o.MyCard.Fields {
		if f.Display == "" {
			t.Fatalf("empty display for %s", f.Key)
		}
		byKey[f.Key] = f
	}
	if byKey["name"].Display != "Example" {
		t.Fatalf("name display = %q, want public greeting", byKey["name"].Display)
	}
	if byKey["phone"].Display != "000****5678" || byKey["email"].Display != "p***@example.org" {
		t.Fatalf("contact masks changed: %+v", byKey)
	}
	for _, secret := range []string{"Example Person", "00012345678", "public@example.org"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("overview leaked %q", secret)
		}
	}
}
