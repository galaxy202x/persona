package recordingext

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
)

//go:embed locales/notices/*.json
var noticeFiles embed.FS

// noticeWords are the words of the notices, by language and key.
var noticeWords = loadNoticeWords("zh-Hans", "en", "ja")

func loadNoticeWords(languages ...string) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, language := range languages {
		raw, err := noticeFiles.ReadFile("locales/notices/" + language + ".json")
		if err != nil {
			panic("recording notices: " + err.Error())
		}
		var words map[string]string
		if err := json.Unmarshal(raw, &words); err != nil {
			panic("recording notices: " + language + ": " + err.Error())
		}
		out[language] = words
	}
	return out
}

// noticeText writes notices in one language.
type noticeText map[string]string

// noticeText is in the language the owner uses now; Chinese when the host never said one, as the texts of a recording.
func (a *runtimeApp) noticeText(ctx context.Context) noticeText {
	a.readOwner(ctx)
	switch language := strings.ToLower(a.owner.get().Language); {
	case strings.HasPrefix(language, "en"):
		return noticeWords["en"]
	case strings.HasPrefix(language, "ja"):
		return noticeWords["ja"]
	}
	return noticeWords["zh-Hans"]
}

// say is the text of key; args are each placeholder and what goes there.
func (t noticeText) say(key string, args ...string) string {
	return strings.NewReplacer(args...).Replace(t[key])
}

// count is the text of key for n of something.
func (t noticeText) count(key string, n int) string {
	form := key + "_other"
	if _, ok := t[key+"_one"]; ok && n == 1 {
		form = key + "_one"
	}
	return t.say(form, "{count}", strconv.Itoa(n))
}

// failedReason says why there are no minutes.
func (t noticeText) failedReason(reason string) string {
	return cmp.Or(t["minutes_failed_reason_"+reason], t["minutes_failed_reason_unusable"])
}

// reminder asks the owner whether recording name is to end.
func (t noticeText) reminder(name, reason string, minutes int) (title, body string) {
	title = t.say("reminder_title")
	if reason != meetingroom.ReminderLong {
		return title, t.say("reminder_quiet", "{name}", name, "{minutes}", strconv.Itoa(minutes))
	}
	return title, t.say("reminder_long", "{name}", name, "{duration}", t.duration(minutes))
}

// duration is in hours from an hour on, as the apps say it.
func (t noticeText) duration(minutes int) string {
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return t.count("reminder_duration_minutes", m)
	case m == 0:
		return t.count("reminder_duration_hours", h)
	}
	return t.say("reminder_duration_hours_minutes", "{hours}", strconv.Itoa(h), "{minutes}", strconv.Itoa(m))
}

// noticeName is what a notice calls the recording of state.
func noticeName(id string, state *docwriter.RecordingState) string {
	if state == nil || state.Meta == nil {
		return id
	}
	return cmp.Or(state.Meta.Name, id)
}

// recordingLink is recording id's page, as every app and the web address it (docs/protocol/deep-links.md).
func recordingLink(id string) string { return "/kb/recordings/" + url.PathEscape(id) }
