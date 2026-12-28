package main

import (
	"strings"
	"testing"
)

func TestPasteElementSensitiveIdentifierBoundaries(t *testing.T) {
	sensitive := []screenElement{
		{ResourceID: "com.shop:id/etPinCode"},
		{ResourceID: "com.shop:id/et_pin"},
		{ResourceID: "com.shop:id/pwdEdit"},
		{ResourceID: "com.shop:id/et_pwd"},
		{ResourceID: "com.shop:id/cvvCode"},
		{ResourceID: "com.shop:id/cvc_field"},
		{ResourceID: "com.shop:id/secretInput"},
		{ResourceID: "com.shop:id/otpCode"},
		{ResourceID: "com.shop:id/otp_input"},
		{ResourceID: "com.shop:id/otpcode"},
		{ResourceID: "com.shop:id/otpinput"},
		{ResourceID: "com.bank:id/totp"},
		{ResourceID: "com.shop:id/totp_code"},
		{ResourceID: "com.shop:id/et_totp"},
		{ResourceID: "com.shop:id/hotp_input"},
		{ResourceID: "com.shop:id/mfaTotp"},
		{ResourceID: "com.shop:id/bankHotpInput"},
		{ResourceID: "com.shop:id/totp6"},
		{ResourceID: "com.shop:id/totp1"},
		{ResourceID: "com.shop:id/otp6"},
		{ResourceID: "com.shop:id/hotp"},
		{ResourceID: "com.shop:id/hotpcode"},
		{ResourceID: "com.shop:id/hotpinput"},
		{ResourceID: "com.shop:id/hotpfield"},
		{ResourceID: "com.shop:id/mfaotp"},
		{Name: "Enter PIN"},
		{Name: "PIN码"},
		{Name: "CVV"},
		{Name: "输入otp"},
		{Name: "短信验证码"},
	}
	for _, el := range sensitive {
		if !pasteElementSensitive(el) {
			t.Errorf("sensitive field not detected: %+v", el)
		}
	}
	plain := []screenElement{
		{Name: "Hotpot"},
		{Name: "Footpath"},
		{Name: "Hotplate"},
		{Name: "Hotpants"},
		{Name: "Hotplug"},
		{Name: "Autopot"},
		{Name: "Desktop"},
		{Name: "Laptop"},
		{Name: "PhotoPicker"},
		{Name: "SlotPicker"},
		{Placeholder: "Search hotpot restaurants"},
		{ResourceID: "com.shop:id/slotPicker"},
		{ResourceID: "com.shop:id/photopicker"},
		{ResourceID: "com.shop:id/description_edit"},
		{Name: "Spinner"},
		{Name: "Shopping cart"},
	}
	for _, el := range plain {
		if pasteElementSensitive(el) {
			t.Errorf("plain field falsely treated as sensitive: %+v", el)
		}
	}
}

func TestInferRequiresForegroundCamelCaseFaceUnlock(t *testing.T) {
	for _, tc := range []struct {
		waitingFor, reason, pkg string
		want                    bool
	}{
		{"hand_to_user", "FaceUnlock required", "com.example.bank", true},
		{"hand_to_user", "需要 FaceUnlock 验证", "com.example.bank", true},
		{"hand_to_user", "surface problem", "com.example.shop", false},
		{"screen_locked", "", "", true},
		{"hand_to_user", "完成滑块验证", "com.example.shop", false},
	} {
		if got := inferRequiresForeground(tc.waitingFor, tc.reason, tc.pkg); got != tc.want {
			t.Errorf("inferRequiresForeground(%q, %q, %q) = %t, want %t", tc.waitingFor, tc.reason, tc.pkg, got, tc.want)
		}
	}
}

// Bounded property test for identifier-aware sensitive field matching across
// snake_case, camelCase, upper case, digit suffixes and CJK adjacency.
func TestPropertyPasteSensitiveClassification(t *testing.T) {
	checked := 0
	sensitiveWords := []string{"pin", "pwd", "cvv", "cvc", "secret", "otp", "totp", "hotp"}
	plainWords := []string{"hotpot", "footpath", "hotplate", "slotpicker", "photopicker", "autopot", "desktop", "laptop", "hotpants", "spinner", "shopping", "description", "surface"}
	prefixes := []string{"", "et", "edit", "input", "login", "app", "field"}
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		word := sensitiveWords[r.IntN(len(sensitiveWords))]
		prefix := prefixes[r.IntN(len(prefixes))]
		upperWord := strings.ToUpper(word)
		titleWord := upperWord[:1] + word[1:]
		forms := []string{
			prefix + "_" + word + "_input",
			prefix + titleWord + "Field",
			prefix + titleWord + "6",
			upperWord + "Edit",
			word + "码",
			"输入" + word,
			word + "2",
		}
		if word == "otp" || word == "totp" || word == "hotp" {
			forms = append(forms,
				word+"code", word+"input", word+"field",
				"mfa"+word, "bank"+titleWord+"Code",
			)
		}
		for _, form := range forms {
			el := screenElement{ResourceID: "com.shop:id/" + form}
			if !pasteElementSensitive(el) {
				t.Fatalf("seed %d: sensitive form %q not detected", seed, form)
			}
			checked++
		}
		plain := plainWords[r.IntN(len(plainWords))]
		plainTitle := strings.ToUpper(plain[:1]) + plain[1:]
		for _, form := range []string{plain, plainTitle, "et" + plainTitle, "my" + plain, "Search " + plain + " restaurants"} {
			el := screenElement{Name: form}
			if pasteElementSensitive(el) {
				t.Fatalf("seed %d: plain form %q falsely treated as sensitive", seed, form)
			}
			checked++
		}
		if !inferRequiresForeground("hand_to_user", "FaceUnlock required", "com.example.bank") {
			t.Fatalf("seed %d: FaceUnlock not routed to foreground", seed)
		}
		checked++
		if !inferRequiresForeground("hand_to_user", "需要 FaceAuth 验证", "com.example.bank") {
			t.Fatalf("seed %d: mixed-case FaceAuth not routed to foreground", seed)
		}
		checked++
		for _, plainFace := range []string{"surface", "interface", "preface", "facet"} {
			if inferRequiresForeground("hand_to_user", plainFace+" detail", "com.example.shop") {
				t.Fatalf("seed %d: plain word %q treated as face biometric", seed, plainFace)
			}
			checked++
		}
	}
	if checked < propertySeeds*16 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*16)
	}
}

func TestPasteElementSensitiveOTPFieldTokenBoundaries(t *testing.T) {
	sensitive := []string{
		"totp", "totp_code", "et_totp", "hotp_input", "mfaTotp", "bankHotpInput",
		"totp6", "totp1", "otp6", "otp1", "mfaotp", "bank_otp", "mfaTOTP",
		"hotp", "hotpcode", "hotpinput", "hotpfield", "HOTPCode", "TOTPInput", "OTP6",
		"totp验证", "输入totp", "totpCode", "hotpCode", "hotp_token", "hotp6",
	}
	for _, id := range sensitive {
		el := screenElement{ResourceID: "com.bank:id/" + id}
		if !pasteElementSensitive(el) {
			t.Errorf("OTP-like field not detected: %q", id)
		}
	}
	plain := []string{
		"hotpot", "Hotpot", "hotpot_search", "slotpicker", "slotPicker", "photopicker",
		"PhotoPicker", "autopot", "desktop", "laptop", "hotplate", "hotpants",
		"hotplug", "hotpress", "hotpoint", "spinner", "shopping",
	}
	for _, id := range plain {
		el := screenElement{ResourceID: "com.shop:id/" + id}
		if pasteElementSensitive(el) {
			t.Errorf("plain field falsely treated as sensitive: %q", id)
		}
	}
}
