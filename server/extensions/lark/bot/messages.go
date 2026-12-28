package bot

// Local strings the plugin itself shows. Host-generated text (press results) already arrives in the
// owner's language; these cover local rejections before the host is consulted.
var messages = map[string]map[string]string{
	"en": {
		"owner_only":       "Only the paired owner can use these buttons.",
		"invalid_callback": "This button is no longer valid.",
		"press_failed":     "The action could not be delivered.",
	},
	"zh-Hans": {
		"owner_only":       "只有配对的主人可以使用这些按钮。",
		"invalid_callback": "这个按钮已失效。",
		"press_failed":     "操作未能送达。",
	},
	"ja": {
		"owner_only":       "このボタンを使えるのはペアリングされた所有者だけです。",
		"invalid_callback": "このボタンは無効です。",
		"press_failed":     "操作を送信できませんでした。",
	},
}

func (s *Service) message(key string) string {
	lang := s.cfg.lang
	if lang == "" {
		lang = "en"
	}
	if table, ok := messages[lang]; ok {
		if text, ok := table[key]; ok && text != "" {
			return text
		}
	}
	return messages["en"][key]
}
