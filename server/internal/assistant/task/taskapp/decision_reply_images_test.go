package taskapp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func testPNGBytes(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func TestCheckTodoAnswerWithImages(t *testing.T) {
	ownerResponses := []string{"decide_yourself", "not_what_i_asked", "explain_first"}
	validImg := []assistantwire.TodoAskAnswerImage{{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(testPNGBytes(t, 2, 2, color.RGBA{R: 20, G: 120, B: 220, A: 255}))}}

	if err := taskapp.CheckTodoAnswer(assistantwire.TodoAskAnswer{Images: validImg}, ownerResponses, 2000); err != nil {
		t.Fatalf("image-only answer rejected: %v", err)
	}
	if err := taskapp.CheckTodoAnswer(assistantwire.TodoAskAnswer{Text: "see screenshot", Images: validImg}, ownerResponses, 2000); err != nil {
		t.Fatalf("text+image answer rejected: %v", err)
	}
	if err := taskapp.CheckTodoAnswer(assistantwire.TodoAskAnswer{Text: "   ", Images: validImg}, ownerResponses, 2000); err == nil {
		t.Fatal("expected whitespace-only text with images to be rejected")
	}
	if err := taskapp.CheckTodoAnswer(assistantwire.TodoAskAnswer{Option: "Repair", Images: validImg}, ownerResponses, 2000); err == nil {
		t.Fatal("expected option + images to be rejected")
	}
	if err := taskapp.CheckTodoAnswer(assistantwire.TodoAskAnswer{Outcome: "later", Images: validImg}, ownerResponses, 2000); err == nil {
		t.Fatal("expected outcome + images to be rejected")
	}
	if err := taskapp.CheckTodoAnswer(assistantwire.TodoAskAnswer{Response: "explain_first", Images: validImg}, ownerResponses, 2000); err == nil {
		t.Fatal("expected response + images to be rejected")
	}
}

func TestParseDecisionReplyImagesValidationAndDigest(t *testing.T) {
	pngA := testPNGBytes(t, 4, 3, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	pngB := testPNGBytes(t, 4, 3, color.RGBA{R: 0, G: 255, B: 0, A: 255})
	b64A := base64.StdEncoding.EncodeToString(pngA)
	b64B := base64.StdEncoding.EncodeToString(pngB)

	stored, wireImgs, digestA, status, _, err := taskapp.ParseDecisionReplyImages([]assistantwire.TodoAskAnswerImage{
		{Mime: "image/png", Data: b64A, Name: "bug.png"},
	})
	if err != nil {
		t.Fatalf("valid png failed: status=%d err=%v", status, err)
	}
	if len(stored) != 1 || len(wireImgs) != 1 || wireImgs[0].Width != 4 || wireImgs[0].Height != 3 || digestA == "" {
		t.Fatalf("unexpected parse result: stored=%d wire=%+v digest=%q", len(stored), wireImgs, digestA)
	}
	_, _, digestB, _, _, err := taskapp.ParseDecisionReplyImages([]assistantwire.TodoAskAnswerImage{
		{Mime: "image/png", Data: b64B, Name: "bug.png"},
	})
	if err != nil || digestB == digestA {
		t.Fatalf("expected distinct digest for distinct bytes: err=%v digestA=%q digestB=%q", err, digestA, digestB)
	}

	// MIME mismatch
	_, _, _, status, _, err = taskapp.ParseDecisionReplyImages([]assistantwire.TodoAskAnswerImage{
		{Mime: "image/jpeg", Data: b64A},
	})
	if err == nil || status != http.StatusBadRequest {
		t.Fatalf("mime mismatch: got status=%d err=%v, want 400", status, err)
	}

	// Unsupported MIME
	_, _, _, status, _, err = taskapp.ParseDecisionReplyImages([]assistantwire.TodoAskAnswerImage{
		{Mime: "image/svg+xml", Data: base64.StdEncoding.EncodeToString([]byte("<svg/>"))},
	})
	if err == nil || status != http.StatusBadRequest {
		t.Fatalf("unsupported mime: got status=%d err=%v, want 400", status, err)
	}

	// Corrupt base64
	_, _, _, status, _, err = taskapp.ParseDecisionReplyImages([]assistantwire.TodoAskAnswerImage{
		{Mime: "image/png", Data: "!!!not-base64!!!"},
	})
	if err == nil || status != http.StatusBadRequest {
		t.Fatalf("corrupt base64: got status=%d err=%v, want 400", status, err)
	}

	// Over count limit
	tooMany := make([]assistantwire.TodoAskAnswerImage, proto.HubImageLimits.For("").PerMessage+1)
	for i := range tooMany {
		tooMany[i] = assistantwire.TodoAskAnswerImage{Mime: "image/png", Data: b64A}
	}
	_, _, _, status, code, err := taskapp.ParseDecisionReplyImages(tooMany)
	if err == nil || status != http.StatusRequestEntityTooLarge || code != proto.CodeImagesOverLimit {
		t.Fatalf("over count limit: got status=%d code=%q err=%v, want 413 %s", status, code, err, proto.CodeImagesOverLimit)
	}
}

func TestDecisionReplyChoiceAndClientMsgID(t *testing.T) {
	if got := taskapp.DecisionReplyChoice("hello", 0, 2000); got != "hello" {
		t.Fatalf("no images: got %q", got)
	}
	if got := taskapp.DecisionReplyChoice("", 1, 2000); got != "[1 image]" {
		t.Fatalf("1 image only: got %q", got)
	}
	if got := taskapp.DecisionReplyChoice("", 3, 2000); got != "[3 images]" {
		t.Fatalf("3 images only: got %q", got)
	}
	if got := taskapp.DecisionReplyChoice("fix header", 2, 2000); got != "fix header [2 images]" {
		t.Fatalf("text+images: got %q", got)
	}
	if got := taskapp.DecisionReplyChoice("", 2, 2000, i18n.ZhHans); got != "[2 张图片]" {
		t.Fatalf("zh-Hans 2 images: got %q", got)
	}
	if got := taskapp.DecisionReplyChoice("", 1, 2000, i18n.Ja); got != "[画像 1 枚]" {
		t.Fatalf("ja 1 image: got %q", got)
	}
	at := time.Date(2026, 12, 28, 10, 0, 0, 123456789, time.UTC)
	plain := taskapp.DecisionSendClientMsgID("t1", at, "s1", "hi")
	if got := taskapp.DecisionSendClientMsgIDWithImages("t1", at, "s1", "hi", ""); got != plain {
		t.Fatalf("empty digest changed client_msg_id: got %q want %q", got, plain)
	}
	withA := taskapp.DecisionSendClientMsgIDWithImages("t1", at, "s1", "hi", "digestA")
	withB := taskapp.DecisionSendClientMsgIDWithImages("t1", at, "s1", "hi", "digestB")
	if withA == plain || withA == withB {
		t.Fatalf("expected distinct client_msg_ids: plain=%q withA=%q withB=%q", plain, withA, withB)
	}
}

func TestReplyImageCacheAndReplayDigestCheck(t *testing.T) {
	var cache taskapp.ReplyImageCache
	pngBytes := testPNGBytes(t, 6, 4, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	stored, _, digest, _, _, err := taskapp.ParseDecisionReplyImages([]assistantwire.TodoAskAnswerImage{
		{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(pngBytes), Name: "capture.png"},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 28, 12, 0, 0, 999, time.UTC)
	askKey := taskapp.DecisionReplyAskKey(at)
	if err := cache.Save(context.Background(), nil, "todo-1", askKey, stored); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := cache.LoadProto(context.Background(), nil, "todo-1", askKey)
	if err != nil || len(loaded) != 1 || loaded[0].Width != 6 || loaded[0].Height != 4 {
		t.Fatalf("LoadProto: err=%v imgs=%+v", err, loaded)
	}
	one, err := cache.ReadOne(context.Background(), nil, "todo-1", askKey, 0)
	if err != nil || !bytes.Equal(one.Data, pngBytes) {
		t.Fatalf("ReadOne: err=%v len=%d", err, len(one.Data))
	}
	encoded := taskapp.EncodeRelayImageRefs([][2]string{{"todo-1", askKey}, {"todo-1", askKey}})
	relayImgs, err := cache.LoadRelayImages(context.Background(), nil, encoded)
	if err != nil || len(relayImgs) != 1 {
		t.Fatalf("LoadRelayImages: err=%v got %d want 1", err, len(relayImgs))
	}
	// LoadRelayImages must surface storage errors so relays retry instead of silently dropping images.
	if _, err := cache.LoadRelayImages(context.Background(), errReplyImageReader{err: errors.New("db down")}, encoded); err == nil {
		t.Fatal("LoadRelayImages should return store error")
	}
	// LoadDecisionReplyImagesForSend verifies both count and byte digest.
	if _, err := cache.LoadDecisionReplyImagesForSend(context.Background(), nil, "todo-1", at, 1, digest); err != nil {
		t.Fatalf("LoadDecisionReplyImagesForSend valid: %v", err)
	}
	if _, err := cache.LoadDecisionReplyImagesForSend(context.Background(), nil, "todo-1", at, 2, digest); err == nil {
		t.Fatal("LoadDecisionReplyImagesForSend should reject count mismatch")
	}
	if _, err := cache.LoadDecisionReplyImagesForSend(context.Background(), nil, "todo-1", at, 1, "wrong-digest"); err == nil {
		t.Fatal("LoadDecisionReplyImagesForSend should reject digest mismatch")
	}
	parsedAt, idx, ok := taskapp.ParseDecisionReplyImageID("decision-reply-" + at.UTC().Format(time.RFC3339Nano) + "-0")
	if !ok || !parsedAt.Equal(at) || idx != 0 {
		t.Fatalf("ParseDecisionReplyImageID: ok=%v at=%v idx=%d", ok, parsedAt, idx)
	}
	if err := agentdelivery.CheckReplayAnswer("[1 image]", "", "Repair", "[1 image]", "", "", digest, digest, false, context.Canceled, context.DeadlineExceeded); err != nil {
		t.Fatalf("same replay digest should pass: %v", err)
	}
	if err := agentdelivery.CheckReplayAnswer("[1 image]", "", "Repair", "[1 image]", "", "", "other-digest", digest, true, context.Canceled, context.DeadlineExceeded); err != context.Canceled {
		t.Fatalf("mismatched replay digest on blocked round: got %v want Canceled", err)
	}
	// Resend button on a blocked round sends choice only (rawText == "" && digest == ""): allowed.
	if err := agentdelivery.CheckReplayAnswer("fix header [1 image]", "", "Repair", "fix header [1 image]", "", "fix header", "", digest, true, context.Canceled, context.DeadlineExceeded); err != nil {
		t.Fatalf("choice-only Resend on blocked image round should pass: %v", err)
	}
	// Long-text collision past decisionTextMax truncation must be rejected via full relayText comparison.
	longA := strings.Repeat("a", 2000) + "-A"
	longB := strings.Repeat("a", 2000) + "-B"
	clipped := taskapp.DecisionReplyChoice(longA, 1, 2000)
	if clipped != taskapp.DecisionReplyChoice(longB, 1, 2000) {
		t.Fatalf("expected identical clipped choices")
	}
	if err := agentdelivery.CheckReplayAnswer(clipped, longB, "Repair", clipped, "", longA, digest, digest, false, context.Canceled, context.DeadlineExceeded); err != context.DeadlineExceeded {
		t.Fatalf("clipped long-text collision should fail: got %v", err)
	}
	// Embedded *db.DB wrappers (like production *repositorystore.Store) must bind atomic reply-image commits.
	ctxWithImgs := taskapp.WithDecisionReplyImages(context.Background(), stored, nil, digest)
	repoStore := repositorystore.New(&db.DB{})
	if _, imgs, needsSave := cache.BindDecisionCommit(ctxWithImgs, repoStore, askKey); needsSave || len(imgs) != 1 {
		t.Fatalf("BindDecisionCommit(*repositorystore.Store): needsSave=%v len=%d, want false, 1", needsSave, len(imgs))
	}
	if _, imgs, needsSave := cache.BindAnswerCommit(ctxWithImgs, repoStore, askKey); needsSave || len(imgs) != 1 {
		t.Fatalf("BindAnswerCommit(*repositorystore.Store): needsSave=%v len=%d, want false, 1", needsSave, len(imgs))
	}
	if _, imgs, needsSave := cache.BindAnswerCommit(ctxWithImgs, errReplyImageReader{}, askKey); !needsSave || len(imgs) != 1 {
		t.Fatalf("BindAnswerCommit(in-memory): needsSave=%v len=%d, want true, 1", needsSave, len(imgs))
	}
	// LoadSignalImagesToParams attaches images and surfaces read errors.
	params := map[string]any{}
	if err := cache.LoadSignalImagesToParams(context.Background(), nil, params, encoded); err != nil {
		t.Fatalf("LoadSignalImagesToParams: %v", err)
	}
	if gotImgs, ok := params["images"].([]proto.Image); !ok || len(gotImgs) != 1 {
		t.Fatalf("LoadSignalImagesToParams images=%#v", params["images"])
	}
	if err := cache.LoadSignalImagesToParams(context.Background(), errReplyImageReader{err: errors.New("read failed")}, map[string]any{}, encoded); err == nil {
		t.Fatal("LoadSignalImagesToParams should surface store error")
	}
}

type errReplyImageReader struct{ err error }

func (e errReplyImageReader) DecisionImagesByAskKey(context.Context, string, string) ([]db.DecisionImage, error) {
	return nil, e.err
}
