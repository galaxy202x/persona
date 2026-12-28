package taskapp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "golang.org/x/image/webp"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	decisionReplyAskKeyPrefix = "reply:"
	decisionReplyImageMaxSide = 8192
	decisionReplyImageMaxName = 200
)

type decisionReplyImageKey struct{}
type decisionReplyImageDigestKey struct{}

// WithDecisionReplyImages attaches validated reply images and their digest to ctx for downstream persistence and sends.
func WithDecisionReplyImages(ctx context.Context, imgs []db.DecisionImageInput, protoImgs []proto.Image, digest string) context.Context {
	if len(imgs) == 0 && len(protoImgs) == 0 && digest == "" {
		return ctx
	}
	ctx = context.WithValue(ctx, decisionReplyImageKey{}, decisionReplyPayload{stored: imgs, proto: protoImgs})
	return context.WithValue(ctx, decisionReplyImageDigestKey{}, digest)
}

type decisionReplyPayload struct {
	stored []db.DecisionImageInput
	proto  []proto.Image
}

// DecisionReplyImagesFromContext returns any validated reply images carried on ctx.
func DecisionReplyImagesFromContext(ctx context.Context) ([]db.DecisionImageInput, []proto.Image, string) {
	p, _ := ctx.Value(decisionReplyImageKey{}).(decisionReplyPayload)
	d, _ := ctx.Value(decisionReplyImageDigestKey{}).(string)
	return p.stored, p.proto, d
}

// DecisionReplyAskKey returns the isolated decision_images ask_key for a round's reply attachments.
func DecisionReplyAskKey(askedAt time.Time) string {
	return decisionReplyAskKeyPrefix + askedAt.UTC().Format(time.RFC3339Nano)
}

// ParseDecisionReplyImages validates optional images attached to a custom decision reply, matching Persona's existing
// chat image limits and magic-byte/header validation. Returns HTTP 413 for count/size limit violations and 400 for
// malformed base64, unsupported/mismatched MIME, or invalid/oversized image dimensions.
func ParseDecisionReplyImages(in []assistantwire.TodoAskAnswerImage) ([]db.DecisionImageInput, []proto.Image, string, int, string, error) {
	if len(in) == 0 {
		return nil, nil, "", 0, "", nil
	}
	limits := proto.HubImageLimits.For("")
	if len(in) > limits.PerMessage {
		return nil, nil, "", http.StatusRequestEntityTooLarge, proto.CodeImagesOverLimit,
			i18n.Err("apierr-images.over_limit", i18n.Args{"n": len(in), "max": limits.PerMessage})
	}
	stored := make([]db.DecisionImageInput, 0, len(in))
	wireImgs := make([]proto.Image, 0, len(in))
	h := sha256.New()
	var lenBuf [8]byte
	for i, row := range in {
		mime := strings.ToLower(strings.TrimSpace(row.Mime))
		switch mime {
		case "image/png", "image/jpeg", "image/webp", "image/gif":
		default:
			return nil, nil, "", http.StatusBadRequest, "", i18n.Err("assistant-tasks.decision_reply_image_mime")
		}
		rawData := strings.TrimSpace(row.Data)
		if rawData == "" {
			return nil, nil, "", http.StatusBadRequest, "", i18n.Err("assistant-tasks.decision_reply_image_invalid")
		}
		data, err := base64.StdEncoding.DecodeString(rawData)
		if err != nil || len(data) == 0 {
			return nil, nil, "", http.StatusBadRequest, "", i18n.Err("assistant-tasks.decision_reply_image_invalid")
		}
		if int64(len(data)) > limits.ImageBytes {
			return nil, nil, "", http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
				i18n.Err("assistant-tasks.decision_reply_image_too_large", i18n.Args{"size": fmt.Sprintf("%d MiB", limits.ImageBytes>>20)})
		}
		detected, _, ok := botcard.DetectImageMIME(data)
		if !ok || detected != mime {
			return nil, nil, "", http.StatusBadRequest, "", i18n.Err("assistant-tasks.decision_reply_image_invalid")
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || "image/"+format != mime {
			return nil, nil, "", http.StatusBadRequest, "", i18n.Err("assistant-tasks.decision_reply_image_invalid")
		}
		if max(cfg.Width, cfg.Height) > decisionReplyImageMaxSide {
			return nil, nil, "", http.StatusBadRequest, "",
				i18n.Err("assistant-tasks.decision_reply_image_too_wide", i18n.Args{"max": decisionReplyImageMaxSide})
		}
		name := cleanReplyImageName(row.Name, i, mime)
		stored = append(stored, db.DecisionImageInput{
			Position: i,
			Mime:     mime,
			Name:     name,
			Data:     data,
		})
		wireImgs = append(wireImgs, proto.Image{
			Mime:   mime,
			Data:   base64.StdEncoding.EncodeToString(data),
			Size:   len(data),
			Width:  cfg.Width,
			Height: cfg.Height,
		})
		writeReplyImageDigest(h, &lenBuf, mime, data)
	}
	return stored, wireImgs, hex.EncodeToString(h.Sum(nil)), 0, "", nil
}

func writeReplyImageDigest(h io.Writer, lenBuf *[8]byte, mime string, data []byte) {
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(mime)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(mime))
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(data)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(data)
}

func digestStoredReplyImages(rows []db.DecisionImage) string {
	h := sha256.New()
	var lenBuf [8]byte
	for _, row := range rows {
		writeReplyImageDigest(h, &lenBuf, row.Mime, row.Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cleanReplyImageName(raw string, index int, mime string) string {
	s := strings.TrimSpace(raw)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > decisionReplyImageMaxName {
		runes := []rune(s)
		s = string(runes[:decisionReplyImageMaxName])
	}
	if s != "" {
		return s
	}
	ext := ".png"
	switch mime {
	case "image/jpeg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	}
	return fmt.Sprintf("reply-%d%s", index+1, ext)
}

// DecisionReplyChoice formats the durable decision-ledger choice text for a custom reply. Image-less replies remain
// unchanged; image-only replies receive a non-empty summary marker, and mixed replies retain the owner's words with
// an image count tag within maxRunes.
func DecisionReplyChoice(text string, imageCount, maxRunes int, lang ...i18n.Lang) string {
	trimmed := strings.TrimSpace(text)
	if imageCount <= 0 {
		return clipRunes(trimmed, maxRunes)
	}
	l := i18n.En
	if len(lang) > 0 && lang[0] != "" {
		l = lang[0]
	}
	tag := i18n.T(l, "assistant-tasks.decision_reply_image_tag_one")
	if imageCount > 1 {
		tag = i18n.T(l, "assistant-tasks.decision_reply_image_tag_many", i18n.Args{"n": imageCount})
	}
	if trimmed == "" {
		return tag
	}
	room := maxRunes - utf8.RuneCountInString(tag) - 1
	if room <= 0 {
		return tag
	}
	return clipRunes(trimmed, room) + " " + tag
}

func clipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

// DecisionSendClientMsgIDWithImages extends DecisionSendClientMsgID with the reply image digest when images are
// attached, keeping image-less replies byte-identical to DecisionSendClientMsgID.
func DecisionSendClientMsgIDWithImages(todoID string, askedAt time.Time, sessionID, text, imageDigest string) string {
	if imageDigest == "" {
		return DecisionSendClientMsgID(todoID, askedAt, sessionID, text)
	}
	return DecisionSendClientMsgID(todoID, askedAt, sessionID, text+"\x00images:"+imageDigest)
}

// ReplyImageCache is a process-local fallback for storeless unit tests when no Postgres decision_images store is wired.
// All fields stay unexported to satisfy application domain rules.
type ReplyImageCache struct {
	mu    sync.Mutex
	items map[string][]db.DecisionImage
}

type replyImageWriter interface {
	PutDecisionImages(context.Context, string, string, []db.DecisionImageInput) error
}

type replyImageReader interface {
	DecisionImagesByAskKey(context.Context, string, string) ([]db.DecisionImage, error)
}

type replyImageSingleReader interface {
	DecisionImageContent(context.Context, string, string, int) (db.DecisionImage, error)
}

// Save stores validated reply images durably in Postgres decision_images when store supports it, or in c when storeless.
func (c *ReplyImageCache) Save(ctx context.Context, store any, todoID, askKey string, imgs []db.DecisionImageInput) error {
	if len(imgs) == 0 {
		return nil
	}
	if w, ok := store.(replyImageWriter); ok {
		return w.PutDecisionImages(ctx, todoID, askKey, imgs)
	}
	rows := make([]db.DecisionImage, 0, len(imgs))
	for _, im := range imgs {
		rows = append(rows, db.DecisionImage{
			TodoID:     todoID,
			EvidenceID: askKey + ":" + strconv.Itoa(im.Position),
			AskKey:     askKey,
			Position:   im.Position,
			Mime:       im.Mime,
			Name:       im.Name,
			Data:       bytes.Clone(im.Data),
		})
	}
	c.mu.Lock()
	if c.items == nil {
		c.items = map[string][]db.DecisionImage{}
	}
	c.items[todoID+"\x00"+askKey] = rows
	c.mu.Unlock()
	return nil
}

// LoadProto reads persisted reply images for (todoID, askKey) as proto.Image payloads for Agent/supervisor delivery.
func (c *ReplyImageCache) LoadProto(ctx context.Context, store any, todoID, askKey string) ([]proto.Image, error) {
	imgs, _, err := c.loadProtoWithDigest(ctx, store, todoID, askKey)
	return imgs, err
}

func (c *ReplyImageCache) loadProtoWithDigest(ctx context.Context, store any, todoID, askKey string) ([]proto.Image, string, error) {
	if askKey == "" {
		return nil, "", nil
	}
	var rows []db.DecisionImage
	if r, ok := store.(replyImageReader); ok {
		var err error
		rows, err = r.DecisionImagesByAskKey(ctx, todoID, askKey)
		if err != nil {
			return nil, "", err
		}
	} else {
		c.mu.Lock()
		rows = c.items[todoID+"\x00"+askKey]
		c.mu.Unlock()
	}
	if len(rows) == 0 {
		return nil, "", nil
	}
	out := make([]proto.Image, 0, len(rows))
	validRows := make([]db.DecisionImage, 0, len(rows))
	for _, row := range rows {
		if len(row.Data) == 0 {
			continue
		}
		img := proto.Image{
			Mime: row.Mime,
			Data: base64.StdEncoding.EncodeToString(row.Data),
			Size: len(row.Data),
		}
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(row.Data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			img.Width, img.Height = cfg.Width, cfg.Height
		}
		out = append(out, img)
		validRows = append(validRows, row)
	}
	if len(out) == 0 {
		return nil, "", nil
	}
	return out, digestStoredReplyImages(validRows), nil
}

// ReadOne reads one persisted reply image by (todoID, askKey, position) for the private image read endpoint.
func (c *ReplyImageCache) ReadOne(ctx context.Context, store any, todoID, askKey string, position int) (db.TodoImage, error) {
	if askKey == "" || position < 0 {
		return db.TodoImage{}, db.ErrTodoImageNotFound
	}
	if r, ok := store.(replyImageSingleReader); ok {
		row, err := r.DecisionImageContent(ctx, todoID, askKey, position)
		if err != nil {
			return db.TodoImage{}, err
		}
		return db.TodoImage{TodoID: todoID, Mime: row.Mime, Name: row.Name, Size: len(row.Data), Data: row.Data}, nil
	}
	c.mu.Lock()
	rows := c.items[todoID+"\x00"+askKey]
	c.mu.Unlock()
	for _, row := range rows {
		if row.Position == position {
			return db.TodoImage{TodoID: todoID, Mime: row.Mime, Name: row.Name, Size: len(row.Data), Data: row.Data}, nil
		}
	}
	return db.TodoImage{}, db.ErrTodoImageNotFound
}

type relayDecisionImageRef struct {
	Todo   string `json:"todo"`
	AskKey string `json:"ask_key"`
}

// EncodeRelayImageRefs serializes unique (todoID, askKey) pairs into a compact comparable JSON string for RelayMessage.
func EncodeRelayImageRefs(pairs [][2]string) string {
	var refs []relayDecisionImageRef
	seen := map[[2]string]bool{}
	for _, pair := range pairs {
		if pair[0] == "" || pair[1] == "" || seen[pair] {
			continue
		}
		seen[pair] = true
		refs = append(refs, relayDecisionImageRef{Todo: pair[0], AskKey: pair[1]})
	}
	if len(refs) == 0 {
		return ""
	}
	raw, err := json.Marshal(refs)
	if err != nil {
		return ""
	}
	return string(raw)
}

// LoadRelayImages loads persisted reply images referenced by a RelayMessage's DecisionImageRefs string, bounded by the
// Hub's per-message image limit so a coalesced supervision digest never exceeds node limits. Storage read errors are
// returned to the caller so the relay can retry instead of silently dropping images.
func (c *ReplyImageCache) LoadRelayImages(ctx context.Context, store any, encoded string) ([]proto.Image, error) {
	if strings.TrimSpace(encoded) == "" {
		return nil, nil
	}
	var refs []relayDecisionImageRef
	if err := json.Unmarshal([]byte(encoded), &refs); err != nil || len(refs) == 0 {
		return nil, nil
	}
	capLimit := proto.HubImageLimits.For("").PerMessage
	var out []proto.Image
	for _, ref := range refs {
		if len(out) >= capLimit {
			break
		}
		imgs, err := c.LoadProto(ctx, store, ref.Todo, ref.AskKey)
		if err != nil {
			return nil, err
		}
		if len(imgs) == 0 {
			continue
		}
		if room := capLimit - len(out); len(imgs) > room {
			imgs = imgs[:room]
		}
		out = append(out, imgs...)
	}
	return out, nil
}

// ParseDecisionReplyImageID parses "decision-reply-<rfc3339nano>-<index>" into its ask timestamp and slot index.
func ParseDecisionReplyImageID(imageID string) (time.Time, int, bool) {
	key, ok := strings.CutPrefix(imageID, "decision-reply-")
	if !ok {
		return time.Time{}, 0, false
	}
	split := strings.LastIndexByte(key, '-')
	if split < 0 {
		return time.Time{}, 0, false
	}
	at, atErr := time.Parse(time.RFC3339Nano, key[:split])
	index, indexErr := strconv.Atoi(key[split+1:])
	if atErr != nil || indexErr != nil || index < 0 {
		return time.Time{}, 0, false
	}
	return at, index, true
}

// WriteDecisionReplyBodyError writes a 413 too_large or 400 error with delivered:"none" for a decision reply body.
func WriteDecisionReplyBodyError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	status, code := http.StatusBadRequest, ""
	if errors.As(err, &tooLarge) {
		status, code = http.StatusRequestEntityTooLarge, proto.CodeTooLarge
		err = fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit)
	}
	body := apierr.LocalizedBody(status, code, err, i18n.OfWriter(w))
	body["delivered"] = "none"
	apierr.WriteBody(w, status, body)
}

// AttachDecisionReplyImages validates in and attaches the decoded images and digest to ctx. On failure it writes an
// HTTP 400 or 413 response with delivered:"none" and returns ok=false.
func AttachDecisionReplyImages(ctx context.Context, w http.ResponseWriter, in []assistantwire.TodoAskAnswerImage) (context.Context, bool) {
	if len(in) == 0 {
		return ctx, true
	}
	stored, wireImgs, digest, status, code, err := ParseDecisionReplyImages(in)
	if err != nil {
		body := apierr.LocalizedBody(status, code, err, i18n.OfWriter(w))
		body["delivered"] = "none"
		apierr.WriteBody(w, status, body)
		return ctx, false
	}
	return WithDecisionReplyImages(ctx, stored, wireImgs, digest), true
}

// DecodeTodoAskAnswer decodes and validates POST /api/v1/todos/{id}/asks/{ask}/answer up to proto.MessageBodyLimit.
func DecodeTodoAskAnswer(ctx context.Context, w http.ResponseWriter, r *http.Request, out *assistantwire.TodoAskAnswer, ownerResponses []string, decisionTextMax int) (context.Context, bool) {
	if err := reqbody.DecodeLarge(w, r, out, proto.MessageBodyLimit); err != nil && !errors.Is(err, io.EOF) {
		WriteDecisionReplyBodyError(w, err)
		return ctx, false
	}
	if err := CheckTodoAnswer(*out, ownerResponses, decisionTextMax); err != nil {
		WriteDecisionReplyBodyError(w, err)
		return ctx, false
	}
	return AttachDecisionReplyImages(ctx, w, out.Images)
}

// DecodeConversationRoute decodes and validates POST /api/v1/assistant/conversations/{id}/route including optional
// decision-reply images. Images are accepted only on decision answers (asked_at != "" && !verification).
func DecodeConversationRoute(ctx context.Context, w http.ResponseWriter, r *http.Request, out any, todoID, text, askedAt *string, verification *bool, images *[]assistantwire.TodoAskAnswerImage) (context.Context, bool) {
	if err := reqbody.DecodeLarge(w, r, out, proto.MessageBodyLimit); err != nil {
		WriteDecisionReplyBodyError(w, err)
		return ctx, false
	}
	hasImages := len(*images) > 0
	if *todoID == "" || strings.TrimSpace(*text) == "" && !hasImages {
		WriteDecisionReplyBodyError(w, errors.New("todo_id and text are required"))
		return ctx, false
	}
	if hasImages && (*askedAt == "" || *verification) {
		WriteDecisionReplyBodyError(w, errors.New("images are only allowed on decision answers"))
		return ctx, false
	}
	if hasImages && *text != "" && strings.TrimSpace(*text) == "" {
		WriteDecisionReplyBodyError(w, errors.New("text cannot be blank"))
		return ctx, false
	}
	return AttachDecisionReplyImages(ctx, w, *images)
}

// LoadDecisionReplyImagesForSend ensures ctx carries persisted reply images matching imageCount and imageDigest.
func (c *ReplyImageCache) LoadDecisionReplyImagesForSend(ctx context.Context, store any, todoID string, askedAt time.Time, imageCount int, imageDigest string) (context.Context, error) {
	if imageCount <= 0 {
		return ctx, nil
	}
	imgs, digest, err := c.loadProtoWithDigest(ctx, store, todoID, DecisionReplyAskKey(askedAt))
	if err != nil {
		return ctx, err
	}
	if len(imgs) != imageCount {
		return ctx, fmt.Errorf("decision reply image count mismatch: stored %d, expected %d", len(imgs), imageCount)
	}
	if imageDigest != "" && digest != imageDigest {
		return ctx, errors.New("decision reply image digest mismatch")
	}
	return WithDecisionReplyImages(ctx, nil, imgs, imageDigest), nil
}

// ApplyReplyImagesToParams attaches any reply images in ctx onto a node send/start params map and returns the
// display-safe text (falling back to DecisionReplyChoice for image-only replies) and the image digest.
func ApplyReplyImagesToParams(ctx context.Context, params map[string]any, text string, maxRunes int) (displayText, digest string) {
	_, imgs, imgDigest := DecisionReplyImagesFromContext(ctx)
	if len(imgs) > 0 {
		params["images"] = imgs
		if strings.TrimSpace(text) == "" {
			return DecisionReplyChoice(text, len(imgs), maxRunes), imgDigest
		}
	}
	return text, imgDigest
}

// EncodeSignalImageRefs extracts unique (todoID, askKey) pairs from a slice via getPair and encodes them for RelayMessage.
func EncodeSignalImageRefs[T any](items []T, getPair func(T) (string, string)) string {
	var pairs [][2]string
	for _, item := range items {
		if todoID, askKey := getPair(item); todoID != "" && askKey != "" {
			pairs = append(pairs, [2]string{todoID, askKey})
		}
	}
	return EncodeRelayImageRefs(pairs)
}

type atomicReplyImageCommitter interface {
	DecisionReplyImagesAtomicCommit() bool
}

// BindDecisionCommit attaches any ctx-carried reply images to ctx for atomic Postgres CommitTodoDecisionAnswer when
// store supports atomic DB image commits (*db.DB and wrappers embedding *db.DB such as *repositorystore.Store).
// Otherwise it returns needsSave=true so the caller saves via ReplyImageCache.Save after committing.
func (c *ReplyImageCache) BindDecisionCommit(ctx context.Context, store any, askKey string) (context.Context, []db.DecisionImageInput, bool) {
	storedImgs, _, _ := DecisionReplyImagesFromContext(ctx)
	if len(storedImgs) == 0 {
		return ctx, nil, false
	}
	if a, ok := store.(atomicReplyImageCommitter); ok && a.DecisionReplyImagesAtomicCommit() {
		return db.WithDecisionReplyImagesCommit(ctx, askKey, storedImgs), storedImgs, false
	}
	return ctx, storedImgs, true
}

// BindAnswerCommit attaches any ctx-carried reply images to ctx for atomic Postgres CommitTodoAnswer when store
// supports atomic DB image commits (*db.DB and wrappers embedding *db.DB such as *repositorystore.Store). Otherwise it
// returns needsSave=true so the caller persists via ReplyImageCache.Save after committing.
func (c *ReplyImageCache) BindAnswerCommit(ctx context.Context, store any, askKey string) (context.Context, []db.DecisionImageInput, bool) {
	return c.BindDecisionCommit(ctx, store, askKey)
}

// LoadSignalImagesToParams resolves DecisionImageAskKey references on list and attaches them to params["images"].
func (c *ReplyImageCache) LoadSignalImagesToParams(ctx context.Context, store any, params map[string]any, refs string) error {
	if refs == "" {
		return nil
	}
	imgs, err := c.LoadRelayImages(ctx, store, refs)
	if err != nil {
		return err
	}
	if len(imgs) > 0 {
		params["images"] = imgs
	}
	return nil
}

// PartitionImageSignals splits items into signals carrying DecisionImageAskKey (to send individually without exceeding
// per-message image limits) and the remaining routine signals.
func PartitionImageSignals[T any](items []T, getAskKey func(T) string) (withImages, routine []T) {
	for _, item := range items {
		if getAskKey(item) != "" {
			withImages = append(withImages, item)
		} else {
			routine = append(routine, item)
		}
	}
	return withImages, routine
}

// RelayImageRefsPresent reports whether any item carries a non-empty DecisionImageAskKey.
func RelayImageRefsPresent[T any](items []T, getAskKey func(T) string) bool {
	for _, item := range items {
		if getAskKey(item) != "" {
			return true
		}
	}
	return false
}

const (
	maxTodoPhotoBytes = 1 << 20
	maxTodoPhotoSide  = 4096
)

// ParseTodoImages applies the meeting-photo input rules before a to-do is created.
func ParseTodoImages[T any](in []T, fields func(T) (id, mime, data, name string), newID func() string) ([]db.TodoImage, int, error) {
	if len(in) > kb.MaxPhotos {
		return nil, http.StatusRequestEntityTooLarge, i18n.Err("assistant-meeting.too_many_images", i18n.Args{"max": kb.MaxPhotos})
	}
	out := make([]db.TodoImage, 0, len(in))
	seen := map[string]bool{}
	for _, row := range in {
		id, mime, rawData, name := fields(row)
		if id == "" {
			id = newID()
		} else {
			var ok bool
			if id, ok = kb.RecordingID(id); !ok {
				return nil, http.StatusBadRequest, i18n.Err("assistant-meeting.bad_ask_id")
			}
		}
		if seen[id] {
			return nil, http.StatusBadRequest, i18n.Err("assistant-meeting.photo_id_reused")
		}
		seen[id] = true
		if mime != kb.PhotoJPEG && mime != kb.PhotoPNG {
			return nil, http.StatusBadRequest, i18n.Err("assistant-meeting.bad_photo_mime")
		}
		data, err := base64.StdEncoding.DecodeString(rawData)
		switch {
		case err != nil || len(data) == 0:
			return nil, http.StatusBadRequest, i18n.Err("assistant-meeting.bad_photo_data")
		case len(data) > maxTodoPhotoBytes:
			return nil, http.StatusRequestEntityTooLarge, i18n.Err("assistant-meeting.image_too_large", i18n.Args{"size": "1 MiB"})
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || "image/"+format != mime || cfg.Width <= 0 || cfg.Height <= 0 {
			return nil, http.StatusBadRequest, i18n.Err("assistant-meeting.bad_photo_data")
		}
		if max(cfg.Width, cfg.Height) > maxTodoPhotoSide {
			return nil, http.StatusBadRequest, i18n.Err("assistant-meeting.photo_too_wide", i18n.Args{"max": maxTodoPhotoSide})
		}
		if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
			return nil, http.StatusBadRequest, i18n.Err("assistant-meeting.bad_photo_data")
		}
		out = append(out, db.TodoImage{ID: id, Mime: mime, Width: cfg.Width, Height: cfg.Height,
			Name: name, Size: len(data), Data: data})
	}
	return out, 0, nil
}

// TodoImageMetadata converts stored to-do image rows to API metadata via makeMeta and retains bytes only when present.
func TodoImageMetadata[T any](todoID string, rows []db.TodoImage, makeMeta func(id, mime string, w, h int, url, name string, size int) T) ([]T, map[string][]byte) {
	if len(rows) == 0 {
		return nil, nil
	}
	out := make([]T, 0, len(rows))
	var contents map[string][]byte
	for _, row := range rows {
		size := row.Size
		if size == 0 {
			size = len(row.Data)
		}
		out = append(out, makeMeta(row.ID, row.Mime, row.Width, row.Height, TodoImageURL(todoID, row.ID), row.Name, size))
		if len(row.Data) > 0 {
			if contents == nil {
				contents = map[string][]byte{}
			}
			contents[row.ID] = row.Data
		}
	}
	return out, contents
}

// LookupTodoImageInMemory finds an in-memory to-do image for storeless tests.
func LookupTodoImageInMemory[T any](todoID, imageID string, items []T, dataByID map[string][]byte,
	fields func(T) (id, mime string, w, h int, name string)) (db.TodoImage, error) {
	for _, meta := range items {
		id, mime, w, h, name := fields(meta)
		if id == imageID {
			data, ok := dataByID[imageID]
			if !ok {
				return db.TodoImage{}, db.ErrTodoImageNotFound
			}
			return db.TodoImage{TodoID: todoID, ID: id, Mime: mime, Width: w, Height: h, Name: name, Size: len(data), Data: data}, nil
		}
	}
	return db.TodoImage{}, db.ErrTodoImageNotFound
}

// CollectTodoImagesInMemory collects all in-memory to-do images for storeless tests.
func CollectTodoImagesInMemory[T any](todoID string, items []T, dataByID map[string][]byte,
	fields func(T) (id, mime string, w, h int, name string)) ([]db.TodoImage, error) {
	out := make([]db.TodoImage, 0, len(items))
	for _, meta := range items {
		id, mime, w, h, name := fields(meta)
		data, ok := dataByID[id]
		if !ok {
			return nil, db.ErrTodoImageNotFound
		}
		out = append(out, db.TodoImage{TodoID: todoID, ID: id, Mime: mime, Width: w, Height: h, Name: name, Size: len(data), Data: data})
	}
	return out, nil
}

// ParseDecisionScreenshotID parses "decision-<rfc3339nano>-<index>" into its ask timestamp and slot index.
func ParseDecisionScreenshotID(imageID string) (time.Time, int, bool) {
	key, ok := strings.CutPrefix(imageID, "decision-")
	if !ok {
		return time.Time{}, 0, false
	}
	split := strings.LastIndexByte(key, '-')
	if split < 0 {
		return time.Time{}, 0, false
	}
	at, atErr := time.Parse(time.RFC3339Nano, key[:split])
	index, indexErr := strconv.Atoi(key[split+1:])
	if atErr != nil || indexErr != nil || index < 0 {
		return time.Time{}, 0, false
	}
	return at, index, true
}

// TodoImageURL builds the private API URL for a to-do image.
func TodoImageURL(todoID, imageID string) string {
	return "/api/v1/tasks/" + url.PathEscape(todoID) + "/images/" + url.PathEscape(imageID)
}

// TodoProtoImages encodes stored to-do image rows into proto.Image payloads.
func TodoProtoImages(rows []db.TodoImage) []proto.Image {
	if len(rows) == 0 {
		return nil
	}
	out := make([]proto.Image, 0, len(rows))
	for _, row := range rows {
		out = append(out, proto.Image{Mime: row.Mime, Data: base64.StdEncoding.EncodeToString(row.Data),
			Size: len(row.Data), Width: row.Width, Height: row.Height})
	}
	return out
}
