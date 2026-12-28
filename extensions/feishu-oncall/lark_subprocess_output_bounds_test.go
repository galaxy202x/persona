package main

import (
	"context"
	"errors"
	"testing"
)

func TestLarkAPIRejectsOversizedResponse(t *testing.T) {
	useCLIStub(t, `
printf '{"ok":true,"data":{"result":"ok"}}'
head -c 9000000 /dev/zero | tr '\0' ' '
`)
	bot := newFeishuBot(nil, defaultExtConfig(), nil)
	if _, err := bot.larkAPI(context.Background(), "GET", "/example", nil, nil); !errors.Is(err, errLarkFailed) {
		t.Fatalf("expected bounded response failure, got %v", err)
	}
}

func TestFeishuBridgeRejectsOversizedResponse(t *testing.T) {
	useCLIStub(t, `
printf '{"data":{"chat_id":"oc_example","name":"Demo","external":false,"user_count":2}}'
head -c 9000000 /dev/zero | tr '\0' ' '
`)
	if _, err := newCLIFeishuBridge().GetChatInfo(context.Background(), "oc_example"); err == nil {
		t.Fatal("oversized CLI response accepted")
	}
}

func TestWatcherBridgeDownloadRejectsOversizedResponse(t *testing.T) {
	useCLIStub(t, `
printf 'png' > img_1.png
printf '{"saved_path":"img_1.png"}'
head -c 9000000 /dev/zero | tr '\0' ' '
`)
	if _, err := newCLIFeishuBridge().DownloadMessageImage(context.Background(), "om_example", "img_1", t.TempDir()); !errors.Is(err, errLarkFailed) {
		t.Fatalf("expected bounded download failure, got %v", err)
	}
}
