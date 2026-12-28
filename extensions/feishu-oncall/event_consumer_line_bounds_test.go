package main

import (
	"context"
	"testing"
	"time"
)

func TestEventConsumerSkipsOversizedLineAndContinues(t *testing.T) {
	useCLIStub(t, `
head -c 4194305 /dev/zero | tr '\0' 'x'
printf '\n'
printf '{"ok":false,"error":{"subtype":"failed_precondition"}}\n'
`)
	bot := newFeishuBot(nil, defaultExtConfig(), nil)
	bot.stopped = false
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if notSubscribed := bot.runEventConsumerOnce(ctx, "im.message.receive_v1"); !notSubscribed {
		t.Fatalf("consumer stopped before reading the following valid event (lastError=%q)", bot.Status().LastError)
	}
}
