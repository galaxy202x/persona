package settings

import (
	"encoding/json"
	"errors"
)

// ParseMutedChat reads the value a change of the muted chats for reply relays takes: a chat ID, or one with a title.
func ParseMutedChat(v json.RawMessage) (chat, title string, err error) {
	if len(v) == 0 || string(v) == "null" {
		return "", "", errors.New(`value must be a chat ID string or {"chat", "title"?}`)
	}
	var str string
	if json.Unmarshal(v, &str) == nil {
		return str, "", nil
	}
	var obj struct {
		Chat  string `json:"chat"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(v, &obj); err != nil {
		return "", "", errors.New(`value must be a chat ID string or {"chat", "title"?}`)
	}
	return obj.Chat, obj.Title, nil
}
