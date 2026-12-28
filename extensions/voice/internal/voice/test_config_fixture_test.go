package voice

import (
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
)

// testConfigFixture constructs a runtime Config directly from a JSON fixture in the internal Config shape.
// Behavior tests (TTS routing, pipeline ordering, interrupts) use it for multi-provider setups; settings parsing is
// covered in config_test.go and speech_services_test.go.
func testConfigFixture(t *testing.T, raw string) (Config, error) {
	t.Helper()
	var c Config
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return c, err
	}
	if err := c.validate(); err != nil {
		return c, err
	}
	return c, nil
}

func rateStringOrEmpty(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// serviceForm builds the initialize config for one legacy-migrated service entry.
func serviceForm(url, kind string) string {
	if kind == "" {
		kind = DialectLive
	}
	return fmt.Sprintf(`{"services":[{"_id":%q,"kind":%q,"url":%q,"models":"m1"}]}`, legacyServiceID, kind, url)
}
