package formats

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxMergeForwardDepth bounds recursive expansion of nested merge_forward containers.
	MaxMergeForwardDepth = 5
	// MaxMergeForwardChildren bounds total rendered child messages across a merge_forward tree.
	MaxMergeForwardChildren = 50
	// MaxMergeForwardRunes bounds total rendered text length (in runes) for a merge_forward tree.
	MaxMergeForwardRunes = 30000

	// nestedForwardLabel is rendered for nested merge_forward containers without issuing extra API calls.
	nestedForwardLabel = "[nested forward]"

	// feishuFileNotInMessageCode is Feishu's 234003 error when a resource key is not owned by the queried message_id.
	feishuFileNotInMessageCode = 234003
)

// IsMissingForwardResourceCode reports whether a Feishu resource download error code means the
// resource is not addressable under the attempted message_id (HTTP 400/404 or Feishu 234003),
// so callers should retry once using the child message_id.
func IsMissingForwardResourceCode(code int) bool {
	return code == 400 || code == 404 || code == feishuFileNotInMessageCode
}

// ForwardItem is one message item in a merge_forward message-detail response.
// Fields stay unexported so the formats library remains free of exported-record types.
type ForwardItem struct {
	messageID      string
	upperMessageID string
	msgType        string
	createTimeMs   int64
	deleted        bool
	senderType     string
	senderID       string
	content        string
	mentions       [][4]string // {key, id, id_type, name}
}

// NewForwardItem constructs a ForwardItem from a decoded message-detail item.
func NewForwardItem(messageID, upperMessageID, msgType string, createTimeMs int64, deleted bool, senderType, senderID, content string, mentions ...[4]string) ForwardItem {
	return ForwardItem{
		messageID:      messageID,
		upperMessageID: upperMessageID,
		msgType:        msgType,
		createTimeMs:   createTimeMs,
		deleted:        deleted,
		senderType:     senderType,
		senderID:       senderID,
		content:        content,
		mentions:       mentions,
	}
}

// ParseForwardItemsResponse decodes a Feishu message-detail response ({"items": [...]}) into ForwardItem values.
func ParseForwardItemsResponse(raw json.RawMessage) ([]ForwardItem, error) {
	var env struct {
		Items []struct {
			MessageID      string `json:"message_id"`
			UpperMessageID string `json:"upper_message_id"`
			MsgType        string `json:"msg_type"`
			CreateTime     string `json:"create_time"`
			Deleted        bool   `json:"deleted"`
			Sender         struct {
				ID         string `json:"id"`
				SenderType string `json:"sender_type"`
			} `json:"sender"`
			Body struct {
				Content string `json:"content"`
			} `json:"body"`
			Mentions []struct {
				Key    string `json:"key"`
				ID     string `json:"id"`
				IDType string `json:"id_type"`
				Name   string `json:"name"`
			} `json:"mentions"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	out := make([]ForwardItem, 0, len(env.Items))
	for _, it := range env.Items {
		ms, _ := strconv.ParseInt(it.CreateTime, 10, 64)
		if ms < 0 {
			ms = 0
		}
		var mentions [][4]string
		for _, m := range it.Mentions {
			mentions = append(mentions, [4]string{m.Key, m.ID, m.IDType, m.Name})
		}
		out = append(out, ForwardItem{
			messageID:      it.MessageID,
			upperMessageID: it.UpperMessageID,
			msgType:        it.MsgType,
			createTimeMs:   ms,
			deleted:        it.Deleted,
			senderType:     it.Sender.SenderType,
			senderID:       it.Sender.ID,
			content:        it.Body.Content,
			mentions:       mentions,
		})
	}
	return out, nil
}

func (i ForwardItem) MessageID() string  { return i.messageID }
func (i ForwardItem) MsgType() string    { return i.msgType }
func (i ForwardItem) Deleted() bool      { return i.deleted }
func (i ForwardItem) SenderType() string { return i.senderType }
func (i ForwardItem) SenderID() string   { return i.senderID }
func (i ForwardItem) Content() string    { return i.content }

// At returns the creation timestamp matching botcard.MsTime semantics.
func (i ForwardItem) At() time.Time {
	if i.createTimeMs <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(i.createTimeMs)
}

func hasInteractiveForwardItem(items []ForwardItem) bool {
	for _, it := range items {
		if !it.deleted && strings.EqualFold(strings.TrimSpace(it.msgType), "interactive") {
			return true
		}
	}
	return false
}

func needsFormatACardLink(items []ForwardItem) bool {
	for _, it := range items {
		if !it.deleted && strings.EqualFold(strings.TrimSpace(it.msgType), "interactive") && !HasCardLink(it.content) {
			return true
		}
	}
	return false
}

func pickCardContent(items []ForwardItem, id string) string {
	for _, it := range items {
		if !it.deleted && it.messageID == id && strings.TrimSpace(it.content) != "" {
			return it.content
		}
	}
	for _, it := range items {
		if !it.deleted && strings.TrimSpace(it.content) != "" {
			return it.content
		}
	}
	return ""
}

func mergeForwardCardLinks(formatB, formatA []ForwardItem) []ForwardItem {
	if len(formatB) == 0 || len(formatA) == 0 {
		return formatB
	}
	aByID := make(map[string]string, len(formatA))
	for _, it := range formatA {
		if !it.deleted && strings.EqualFold(strings.TrimSpace(it.msgType), "interactive") && it.messageID != "" {
			aByID[it.messageID] = it.content
		}
	}
	if len(aByID) == 0 {
		return formatB
	}
	out := make([]ForwardItem, len(formatB))
	copy(out, formatB)
	for i, it := range out {
		if it.deleted || !strings.EqualFold(strings.TrimSpace(it.msgType), "interactive") {
			continue
		}
		rawA, ok := aByID[it.messageID]
		if !ok {
			continue
		}
		if (strings.TrimSpace(it.content) == "" || IsCardUpgradeFallback(it.content)) &&
			strings.TrimSpace(rawA) != "" && !IsCardUpgradeFallback(rawA) {
			out[i].content = rawA
			continue
		}
		out[i].content = MergeCardLink(it.content, rawA)
	}
	return out
}

func resolvedForwardCardText(item ForwardItem) string {
	return resolveCardTextWithMentions(item.content, "", item.mentions)
}

// FormatForwardBody formats the display text of one forwarded child item.
func FormatForwardBody(item ForwardItem, nested bool, imagePlaceholder string) string {
	if nested || strings.EqualFold(strings.TrimSpace(item.msgType), "merge_forward") {
		return nestedForwardLabel
	}
	pairs := item.mentionPairs()
	switch strings.ToLower(strings.TrimSpace(item.msgType)) {
	case "interactive":
		if text := resolvedForwardCardText(item); text != "" {
			return text
		}
	case "text":
		var v struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(item.content), &v) == nil {
			if text := strings.TrimSpace(ReplaceMentionKeys(v.Text, pairs)); text != "" {
				return text
			}
		}
	case "post":
		if text := strings.TrimSpace(ReplaceMentionKeys(ExtractMessageText(json.RawMessage(item.content)), pairs)); text != "" {
			return text
		}
	case "image":
		if len(ExtractForwardMedia("image", item.content)) > 0 && imagePlaceholder != "" {
			return imagePlaceholder
		}
	case "file":
		var v struct {
			FileName string `json:"file_name"`
		}
		if json.Unmarshal([]byte(item.content), &v) == nil && strings.TrimSpace(v.FileName) != "" {
			return "[file: " + strings.TrimSpace(v.FileName) + "]"
		}
	case "audio":
		return "[audio]"
	case "media":
		return "[video]"
	case "sticker":
		return "[sticker]"
	case "share_chat":
		return "[shared chat]"
	case "share_user":
		return "[shared contact]"
	case "location":
		var v struct {
			Name      string `json:"name"`
			Longitude string `json:"longitude"`
			Latitude  string `json:"latitude"`
		}
		if json.Unmarshal([]byte(item.content), &v) == nil {
			if coords := strings.TrimSpace(v.Name + " " + v.Latitude + "," + v.Longitude); coords != "," {
				return "[location] " + coords
			}
		}
	case "todo":
		var v struct {
			Summary json.RawMessage `json:"summary"`
		}
		if json.Unmarshal([]byte(item.content), &v) == nil {
			if summary := strings.TrimSpace(ReplaceMentionKeys(ExtractMessageText(v.Summary), pairs)); summary != "" {
				return "[todo] " + summary
			}
		}
	case "vote":
		var v struct {
			Topic   string   `json:"topic"`
			Options []string `json:"options"`
		}
		if json.Unmarshal([]byte(item.content), &v) == nil {
			opts := strings.Join(v.Options, " / ")
			switch {
			case v.Topic != "" && opts != "":
				return "[vote] " + v.Topic + ": " + opts
			case v.Topic != "":
				return "[vote] " + v.Topic
			case opts != "":
				return "[vote] " + opts
			}
		}
	}
	return "[" + item.msgType + "]"
}

func (i ForwardItem) mentionPairs() [][2]string {
	if len(i.mentions) == 0 {
		return nil
	}
	pairs := make([][2]string, 0, len(i.mentions))
	for _, m := range i.mentions {
		pairs = append(pairs, [2]string{m[0], m[3]})
	}
	return pairs
}

// FeishuMessagesParams returns the appCall parameter map for FeishuMessages.
func FeishuMessagesParams(id string, userCardContent bool) map[string]any {
	if userCardContent {
		return map[string]any{"message_id": id, "user_card_content": true}
	}
	return map[string]any{"message_id": id}
}

// ResolveQuotedItemText resolves display text for a quoted message item, fetching
// user_card_content (Format B) for interactive cards and falling back to Format A.
func ResolveQuotedItemText(it ForwardItem, fetchCard func() ([]ForwardItem, error)) string {
	if strings.EqualFold(strings.TrimSpace(it.msgType), "interactive") {
		rawB := ""
		mentions := it.mentions
		if fetchCard != nil {
			if cards, err := fetchCard(); err == nil {
				rawB = pickCardContent(cards, it.messageID)
				if len(mentions) == 0 {
					for _, c := range cards {
						if !c.deleted && (c.messageID == it.messageID || len(cards) == 1) && len(c.mentions) > 0 {
							mentions = c.mentions
							break
						}
					}
				}
			}
		}
		if resolved := resolveCardTextWithMentions(rawB, it.content, mentions); resolved != "" {
			return resolved
		}
	}
	return FormatForwardBody(it, false, "")
}

func resolveCardTextWithMentions(formatB, formatA string, mentions [][4]string) string {
	text := ResolveCardText(formatB, formatA)
	if text == "" || len(mentions) == 0 {
		return text
	}
	pairs := make([][2]string, 0, len(mentions))
	for _, m := range mentions {
		pairs = append(pairs, [2]string{m[0], m[3]})
	}
	return ReplaceMentionKeys(text, pairs)
}

// ExpandMergeForward resolves a merge_forward message by preferring Format B (user_card_content),
// falling back to Format A on error, complementing missing card_link fields from Format A when
// interactive children are present, and rendering the bounded nested tree and attachments.
// When existingFormatA is non-empty and has no interactive children, no extra fetch is performed.
func ExpandMergeForward(
	containerID string,
	existingFormatA []ForwardItem,
	fetch func(userCardContent bool) ([]ForwardItem, error),
	formatLine func(item ForwardItem, depth int, nested bool) string,
	clippedLine string,
	emptyText string,
) (ForwardRenderResult, error) {
	if len(existingFormatA) > 0 && !hasInteractiveForwardItem(existingFormatA) {
		return RenderMergeForward(containerID, existingFormatA, formatLine, clippedLine, emptyText), nil
	}
	items, err := fetch(true)
	isFormatB := err == nil && len(items) > 0
	formatA := existingFormatA
	if !isFormatB {
		if len(formatA) > 0 {
			items = formatA
		} else {
			items, err = fetch(false)
			if err != nil {
				return ForwardRenderResult{}, err
			}
		}
	}
	if isFormatB {
		if len(formatA) == 0 && needsFormatACardLink(items) {
			if a, errA := fetch(false); errA == nil {
				formatA = a
			}
		}
		if len(formatA) > 0 {
			items = mergeForwardCardLinks(items, formatA)
		}
	}
	return RenderMergeForward(containerID, items, formatLine, clippedLine, emptyText), nil
}

// ForwardAttachment is one deduplicated media item collected from a merge_forward tree.
// PrimaryMessageID holds the outer merge_forward container ID; FallbackMessageID holds the
// owning child message ID to retry on 400/404/234003.
type ForwardAttachment struct {
	primaryMessageID  string
	fallbackMessageID string
	kind              string
	key               string
	name              string
}

func (a ForwardAttachment) PrimaryMessageID() string  { return a.primaryMessageID }
func (a ForwardAttachment) FallbackMessageID() string { return a.fallbackMessageID }
func (a ForwardAttachment) Kind() string              { return a.kind }
func (a ForwardAttachment) Key() string               { return a.key }
func (a ForwardAttachment) Name() string              { return a.name }

// ForwardRenderResult holds the bounded rendered text and deduplicated child attachments
// of a merge_forward tree.
type ForwardRenderResult struct {
	text        string
	attachments []ForwardAttachment
	truncated   bool
}

func (r ForwardRenderResult) Text() string                     { return r.text }
func (r ForwardRenderResult) Attachments() []ForwardAttachment { return r.attachments }
func (r ForwardRenderResult) Truncated() bool                  { return r.truncated }

// ExtractForwardMedia extracts downloadable media keys (image, file, audio, media, and
// embedded post images/videos) from one forwarded child message payload.
func ExtractForwardMedia(msgType, content string) []ForwardAttachment {
	var out []ForwardAttachment
	switch strings.ToLower(strings.TrimSpace(msgType)) {
	case "image":
		var v struct {
			ImageKey string `json:"image_key"`
		}
		if json.Unmarshal([]byte(content), &v) == nil && strings.TrimSpace(v.ImageKey) != "" {
			out = append(out, ForwardAttachment{kind: "image", key: strings.TrimSpace(v.ImageKey)})
		}
	case "file", "audio", "media":
		var v struct {
			FileKey  string `json:"file_key"`
			FileName string `json:"file_name"`
		}
		if json.Unmarshal([]byte(content), &v) == nil && strings.TrimSpace(v.FileKey) != "" {
			name := strings.TrimSpace(v.FileName)
			if name == "" {
				switch strings.ToLower(strings.TrimSpace(msgType)) {
				case "audio":
					name = "audio.opus"
				case "media":
					name = "video.mp4"
				default:
					name = "file"
				}
			}
			out = append(out, ForwardAttachment{kind: "file", key: strings.TrimSpace(v.FileKey), name: name})
		}
	case "post":
		out = append(out, extractPostForwardMedia(content)...)
	}
	return out
}

func extractPostForwardMedia(content string) []ForwardAttachment {
	m, ok := parseCardJSONMap(content)
	if !ok {
		return nil
	}
	post, ok := unwrapPostObject(m)
	if !ok {
		return nil
	}
	paras, ok := post["content"].([]any)
	if !ok {
		return nil
	}
	var out []ForwardAttachment
	for _, rawPara := range paras {
		elems, ok := rawPara.([]any)
		if !ok {
			continue
		}
		for _, rawNode := range elems {
			node, ok := rawNode.(map[string]any)
			if !ok {
				continue
			}
			switch strings.ToLower(stringField(node, "tag")) {
			case "img":
				if key := stringField(node, "image_key"); key != "" {
					out = append(out, ForwardAttachment{kind: "image", key: key})
				}
			case "media":
				if key := stringField(node, "file_key"); key != "" {
					name := firstNonEmptyStr(stringField(node, "file_name"), "video.mp4")
					out = append(out, ForwardAttachment{kind: "file", key: key, name: name})
				}
			}
		}
	}
	return out
}

// RenderMergeForward builds an in-memory tree keyed by upper_message_id, sorts children
// chronologically at each level, walks up to MaxMergeForwardDepth levels, MaxMergeForwardChildren
// messages, and MaxMergeForwardRunes total runes, and collects deduplicated child attachments.
func RenderMergeForward(
	containerID string,
	items []ForwardItem,
	formatLine func(item ForwardItem, depth int, nested bool) string,
	clippedLine string,
	emptyText string,
) ForwardRenderResult {
	childrenByParent := make(map[string][]ForwardItem)
	for _, it := range items {
		if it.deleted || it.upperMessageID == "" || it.messageID == containerID {
			continue
		}
		childrenByParent[it.upperMessageID] = append(childrenByParent[it.upperMessageID], it)
	}
	for parentID, list := range childrenByParent {
		slices.SortStableFunc(list, func(a, b ForwardItem) int {
			return cmp.Compare(a.createTimeMs, b.createTimeMs)
		})
		childrenByParent[parentID] = list
	}
	if formatLine == nil {
		formatLine = defaultForwardLine
	}

	var (
		lines       []string
		attachments []ForwardAttachment
		seenAttach  = make(map[string]struct{})
		visited     = map[string]bool{containerID: true}
		runeCount   int
		childCount  int
		truncated   bool
	)

	var walk func(parentID string, depth int)
	walk = func(parentID string, depth int) {
		for _, child := range childrenByParent[parentID] {
			if truncated {
				return
			}
			if childCount >= MaxMergeForwardChildren {
				truncated = true
				return
			}
			childCount++
			isNested := strings.EqualFold(strings.TrimSpace(child.msgType), "merge_forward")
			line := formatLine(child, depth, isNested)
			if depth > 0 {
				line = indentForwardLine(line, depth)
			}
			sep := 0
			if len(lines) > 0 {
				sep = 1
			}
			lineRunes := utf8.RuneCountInString(line)
			if runeCount+sep+lineRunes > MaxMergeForwardRunes {
				if len(lines) == 0 {
					clipped, _ := clipCardRunes(line, MaxMergeForwardRunes)
					if clipped != "" {
						lines = append(lines, clipped)
						runeCount = utf8.RuneCountInString(clipped)
					}
				}
				truncated = true
				return
			}
			lines = append(lines, line)
			runeCount += sep + lineRunes

			if !isNested {
				for _, att := range ExtractForwardMedia(child.msgType, child.content) {
					dedupeKey := att.kind + ":" + att.key
					if _, exists := seenAttach[dedupeKey]; exists {
						continue
					}
					seenAttach[dedupeKey] = struct{}{}
					fallbackID := child.messageID
					if fallbackID == containerID {
						fallbackID = ""
					}
					attachments = append(attachments, ForwardAttachment{
						primaryMessageID:  containerID,
						fallbackMessageID: fallbackID,
						kind:              att.kind,
						key:               att.key,
						name:              att.name,
					})
				}
				continue
			}

			if child.messageID == "" || visited[child.messageID] {
				continue
			}
			if depth >= MaxMergeForwardDepth {
				if len(childrenByParent[child.messageID]) > 0 {
					truncated = true
				}
				continue
			}
			visited[child.messageID] = true
			walk(child.messageID, depth+1)
			delete(visited, child.messageID)
		}
	}

	walk(containerID, 0)
	if len(lines) == 0 {
		return ForwardRenderResult{text: emptyText, attachments: attachments}
	}
	joined := strings.Join(lines, "\n")
	if truncated && clippedLine != "" {
		joined = appendClippedWithinBudget(joined, clippedLine, MaxMergeForwardRunes)
	}
	return ForwardRenderResult{
		text:        joined,
		attachments: attachments,
		truncated:   truncated,
	}
}

func indentForwardLine(line string, depth int) string {
	prefix := strings.Repeat("  ", depth)
	return prefix + strings.ReplaceAll(line, "\n", "\n"+prefix)
}

func appendClippedWithinBudget(text, clippedLine string, maxRunes int) string {
	clippedRunes := utf8.RuneCountInString(clippedLine)
	if clippedRunes >= maxRunes {
		out, _ := clipCardRunes(clippedLine, maxRunes)
		return out
	}
	allowed := maxRunes - clippedRunes - 1
	if utf8.RuneCountInString(text) > allowed {
		text, _ = clipCardRunes(text, allowed)
	}
	if text == "" {
		return clippedLine
	}
	return text + "\n" + clippedLine
}

func defaultForwardLine(item ForwardItem, _ int, nested bool) string {
	return FormatForwardBody(item, nested, "[image]")
}
