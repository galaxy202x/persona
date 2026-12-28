package imports

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

func TestParsePasteRejectsMonthDayWithoutValidToday(t *testing.T) {
	for _, today := range []model.Day{"", "20", "202"} {
		lines, unread, _ := ParsePaste("牛奶 1 月 2 日", today)
		if len(lines) != 0 || len(unread) != 1 || !strings.Contains(unread[0].Why, "日期") {
			t.Fatalf("today=%q: lines=%+v unread=%+v", today, lines, unread)
		}
	}
	lines, unread, _ := ParsePaste("牛奶 1 月 2 日", "2026-11-26")
	if len(lines) != 1 || len(unread) != 0 || lines[0].Expires != "2026-01-02" {
		t.Fatalf("valid today: lines=%+v unread=%+v", lines, unread)
	}
}
