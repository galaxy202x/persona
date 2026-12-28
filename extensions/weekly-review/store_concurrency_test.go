package main

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

func TestConcurrentPreparationSettingsMeetingAndHistory(test *testing.T) {
	fixture := testService(test, friday)
	ctx := test.Context()
	settings := defaultSettings()
	settings.Enabled = true
	settings.Sources = reviewSettingsSources{Assistant: true}
	must(test, fixture.save(ctx, settingKey, settings, ""))
	_, err := fixture.begin(ctx, friday, false)
	must(test, err)
	peer := newService()
	peer.hub, peer.now, peer.loc, peer.lang = fixture.hub, fixture.now, fixture.loc, fixture.lang

	start := make(chan struct{})
	var group sync.WaitGroup
	failures := make(chan error, 8)
	for index := range 8 {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			<-start
			switch index % 4 {
			case 0:
				_, err := fixture.writeSettings(ctx, []byte(fmt.Sprintf(`{"enabled":true,"weekday":%d,"time":"17:00","sources":{"assistant":true}}`, 1+index%2)), "")
				if err != nil && rpcCode(err) != "storage_conflict" {
					failures <- err
				}
			case 1:
				_, err := peer.writeSettings(ctx, []byte(fmt.Sprintf(`{"enabled":true,"weekday":%d,"time":"17:00","sources":{"assistant":true}}`, 1+index%2)), "")
				if err != nil && rpcCode(err) != "storage_conflict" {
					failures <- err
				}
			case 2:
				if err := fixture.meetingClock(ctx); err != nil {
					failures <- err
				}
			case 3:
				if _, err := fixture.historyCall(ctx, "call", json.RawMessage(`{"contribution":"weeklyreview_trends","args":{"weeks":4}}`)); err != nil {
					failures <- err
				}
			}
		}(index)
	}
	group.Add(1)
	go func() {
		defer group.Done()
		<-start
		if err := fixture.prepareWaiting(ctx); err != nil {
			failures <- err
		}
	}()
	close(start)
	group.Wait()
	close(failures)
	for err := range failures {
		test.Fatalf("concurrent operation failed: %v", err)
	}

	record, err := fixture.review(ctx, weekID("2026-W49"))
	must(test, err)
	if record.State != reviewStateReady || record.Version != 1 {
		test.Fatalf("review state=%s version=%d", record.State, record.Version)
	}
	index, _, err := fixture.list(ctx)
	must(test, err)
	if len(index.Reviews) != 1 || index.Reviews[0] != summaryOf(record.reviewData) {
		test.Fatalf("index disagrees with stored record: %+v", index)
	}
	current, _, err := fixture.settings(ctx)
	must(test, err)
	if !current.Enabled || current.Weekday < 1 || current.Weekday > 2 {
		test.Fatalf("settings corrupted: %+v", current)
	}
	fixture.storage.mu.Lock()
	defer fixture.storage.mu.Unlock()
	for key := range fixture.storage.entries {
		if key == reviewKey(record.ID) || key == indexKey || key == settingKey {
			continue
		}
		test.Errorf("unexpected storage key %s", key)
	}
	if len(fixture.storage.blobs) != 0 {
		test.Fatalf("leaked blobs: %d", len(fixture.storage.blobs))
	}
}
