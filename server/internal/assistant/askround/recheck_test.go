package askround

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestCheckArguments(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	rapid.Check(t, func(r *rapid.T) {
		outcome := rapid.SampledFrom([]string{"valid", "unknown"}).Draw(r, "outcome")
		basis := rapid.String().Draw(r, "basis")
		if rapid.Bool().Draw(r, "boundary") {
			basis = strings.Repeat(rapid.SampledFrom([]string{"界", "a", " ", "\x00", "🐟"}).Draw(r, "rune"), rapid.SampledFrom([]int{0, 1, 499, 500, 501}).Draw(r, "size"))
		}
		quoted, err := json.Marshal(basis)
		if err != nil {
			r.Fatal(err)
		}
		pair := fmt.Sprintf(`"ask_%s":%s`, outcome, quoted)
		raw := `{"id":"todo_ask_a",` + pair + `}`
		c, err := parseCheck([]byte(raw), now)
		if strings.TrimSpace(basis) == "" || utf8.RuneCountInString(basis) > 500 || strings.ContainsRune(basis, 0) {
			if err == nil {
				r.Fatalf("accepted invalid basis %q", basis)
			}
		} else if err != nil || c.Basis != strings.TrimSpace(basis) || string(c.Outcome) != outcome || !c.At.Equal(now) {
			r.Fatalf("bad check: %+v (%v)", c, err)
		}
		invalid := rapid.SampledFrom([]string{
			`{"id":"a","id":"b",` + pair + `}`, `{"id":"a",` + pair + `,` + pair + `}`, `{"id":null,` + pair + `}`,
			`{"id":"a","ask_` + outcome + `":null}`, `{"id":"a","ask_` + outcome + `":[]}`,
			`{"id":"a",` + pair + `,"notes":"edit"}`, `{"id":"a","ask_valid":"yes","ask_unknown":"no"}`,
			"{" + pair + "}", raw[:len(raw)-1], raw + "null",
		}).Draw(r, "invalid")
		if _, err := parseCheck([]byte(invalid), now); err == nil {
			r.Fatalf("accepted malformed arguments %s", invalid)
		}
	})
}

func TestCheckRejectsDuplicateOutcome(t *testing.T) {
	if _, err := parseCheck([]byte(`{"id":"a","ask_valid":"first","ask_valid":"replacement"}`), time.Now()); err == nil {
		t.Fatal("the last duplicate replaced the first source report")
	}
}
