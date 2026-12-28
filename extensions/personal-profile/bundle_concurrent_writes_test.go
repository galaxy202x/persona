package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func bundleErrorCode(err error) string {
	var rpc *ext.Error
	if errors.As(err, &rpc) {
		return rpc.Code
	}
	return "unexpected"
}

func mustCustomType(t *testing.T, app *vaultApp, version uint64) bundleReceipt {
	t.Helper()
	res := mustAction(t, app, "save_custom_type", fmt.Sprintf(`{"version":%d,"name":"Warranty","icon":"folder","fields":[{"key":"f_1","label":"Plan","widget":"text","default_sensitivity":2},{"key":"f_2","label":"Serial","widget":"number","default_sensitivity":3}]}`, version))
	var receipt bundleReceipt
	if err := json.Unmarshal(res.Data, &receipt); err != nil || receipt.ID == "" || receipt.Version != version+1 {
		t.Fatalf("custom type receipt: %s (%v)", res.Data, err)
	}
	return receipt
}

func TestBundleConcurrentSameVersionWrites(t *testing.T) {
	app := testBundle(t, seedSampleVault(t))
	start := propertyOverview(t, app)
	ct := mustCustomType(t, app, start.Version)
	version := ct.Version
	const workers = 8
	for round := 0; round < 4; round++ {
		startGate := make(chan struct{})
		results := make(chan error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-startGate
				var params string
				switch i % 3 {
				case 0:
					params = fmt.Sprintf(`{"version":%d,"template_id":%q,"fields":{"f_1":"plan-%d"}}`, version, ct.ID, i)
				case 1:
					params = fmt.Sprintf(`{"version":%d,"id":%q,"name":"Warranty %d","icon":"folder","fields":[{"key":"f_1","label":"Plan","widget":"text","default_sensitivity":2},{"key":"f_2","label":"Serial","widget":"number","default_sensitivity":3}]}`, version, ct.ID, i)
				default:
					params = fmt.Sprintf(`{"version":%d,"template_id":"contact","fields":{"purpose":"p-%d"}}`, version, i)
				}
				_, err := runAction(t, app, []string{"save_record", "save_custom_type", "save_record"}[i%3], params, testDeviceID)
				results <- err
			}(i)
		}
		close(startGate)
		wg.Wait()
		close(results)
		successes := 0
		for err := range results {
			if err == nil {
				successes++
				continue
			}
			if code := bundleErrorCode(err); code != "conflict" && code != "in_use" {
				t.Fatalf("round %d: unexpected error %v", round, err)
			}
		}
		if successes != 1 {
			t.Fatalf("round %d: %d writes won, want exactly 1", round, successes)
		}
		version++
		o := propertyOverview(t, app)
		if o.Version != version {
			t.Fatalf("round %d: version %d, want %d", round, o.Version, version)
		}
		recordsOfType := 0
		for _, rec := range o.Records {
			if rec.TemplateID == ct.ID {
				recordsOfType++
			}
		}
		if o.Counts[ct.ID] != recordsOfType {
			t.Fatalf("round %d: count %d for %d records", round, o.Counts[ct.ID], recordsOfType)
		}
	}
}

func TestBundleConcurrentCustomTypeDeleteAndRecordWrite(t *testing.T) {
	for round := 0; round < 4; round++ {
		app := testBundle(t, seedSampleVault(t))
		start := propertyOverview(t, app)
		ct := mustCustomType(t, app, start.Version)
		version := ct.Version

		startGate := make(chan struct{})
		var wg sync.WaitGroup
		results := make(chan error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startGate
			_, err := runAction(t, app, "save_record", fmt.Sprintf(`{"version":%d,"template_id":%q,"fields":{"f_1":"plan"}}`, version, ct.ID), testDeviceID)
			results <- err
		}()
		go func() {
			defer wg.Done()
			<-startGate
			_, err := runAction(t, app, "delete_custom_type", fmt.Sprintf(`{"version":%d,"id":%q}`, version, ct.ID), testDeviceID)
			results <- err
		}()
		close(startGate)
		wg.Wait()
		close(results)

		successes := 0
		for err := range results {
			if err == nil {
				successes++
			} else if code := bundleErrorCode(err); code != "conflict" && code != "in_use" {
				t.Fatalf("round %d: unexpected error %v", round, err)
			}
		}
		if successes != 1 {
			t.Fatalf("round %d: %d operations won, want exactly 1", round, successes)
		}
		o := propertyOverview(t, app)
		if o.Version != version+1 {
			t.Fatalf("round %d: version %d, want %d", round, o.Version, version+1)
		}
		typePresent := false
		for _, tmpl := range o.Templates {
			if tmpl.ID == ct.ID {
				typePresent = true
			}
		}
		recordsOfType := 0
		for _, rec := range o.Records {
			if rec.TemplateID == ct.ID {
				recordsOfType++
			}
		}
		if typePresent != (recordsOfType > 0) {
			t.Fatalf("round %d: type present=%v with %d records", round, typePresent, recordsOfType)
		}
		if recordsOfType > 0 {
			// A record still pins the custom type: deleting it must fail in_use.
			_, err := runAction(t, app, "delete_custom_type", fmt.Sprintf(`{"version":%d,"id":%q}`, o.Version, ct.ID), testDeviceID)
			if code := bundleErrorCode(err); code != "in_use" {
				t.Fatalf("round %d: delete of in-use type: %v", round, err)
			}
		}
	}
}

func TestBundleConcurrentReadersDuringWrites(t *testing.T) {
	app := testBundle(t, seedSampleVault(t))
	start := propertyOverview(t, app)
	startVersion := start.Version
	startRecords := len(start.Records)
	const (
		writes  = 24
		readers = 6
		reads   = 40
	)

	var readerErrors atomic.Int64
	var readOK atomic.Int64
	var writerErrors atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			lastVersion := startVersion
			for j := 0; j < reads; j++ {
				raw := queryDataNoFatal(t, app, "overview", "{}")
				if raw == "" {
					readerErrors.Add(1)
					continue
				}
				var o bundleOverview
				if err := json.Unmarshal([]byte(raw), &o); err != nil || o.Status != "ready" || o.Version < lastVersion {
					readerErrors.Add(1)
					continue
				}
				lastVersion = o.Version
				if len(o.Records) > 0 {
					rec := o.Records[j%len(o.Records)]
					recRaw := queryDataNoFatal(t, app, "record", fmt.Sprintf(`{"id":%q}`, rec.ID))
					var detail bundleRecord
					if recRaw == "" || json.Unmarshal([]byte(recRaw), &detail) != nil || detail.ID != rec.ID {
						readerErrors.Add(1)
						continue
					}
				}
				readOK.Add(1)
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < writes; i++ {
			for attempt := 0; attempt < 64; attempt++ {
				raw := queryDataNoFatal(t, app, "overview", "{}")
				var o bundleOverview
				if raw == "" || json.Unmarshal([]byte(raw), &o) != nil {
					writerErrors.Add(1)
					return
				}
				_, err := runAction(t, app, "save_record", fmt.Sprintf(`{"version":%d,"template_id":"contact","fields":{"purpose":"writer-%d"}}`, o.Version, i), testDeviceID)
				if err == nil {
					break
				}
				if code := bundleErrorCode(err); code != "conflict" {
					writerErrors.Add(1)
					return
				}
			}
		}
	}()
	wg.Wait()

	if writerErrors.Load() != 0 || readerErrors.Load() != 0 {
		t.Fatalf("writer errors=%d reader errors=%d", writerErrors.Load(), readerErrors.Load())
	}
	if readOK.Load() < readers*reads {
		t.Fatalf("readers completed %d/%d reads", readOK.Load(), readers*reads)
	}
	final := propertyOverview(t, app)
	if final.Version != startVersion+writes || len(final.Records) != startRecords+writes {
		t.Fatalf("final version=%d records=%d, want %d/%d", final.Version, len(final.Records), startVersion+writes, startRecords+writes)
	}
}

func queryDataNoFatal(t *testing.T, app *vaultApp, name, params string) string {
	t.Helper()
	res, err := app.bundleQuery(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: name, Params: json.RawMessage(params), ViewerDeviceID: testDeviceID}})
	if err != nil || res == nil {
		return ""
	}
	return string(res.Data)
}

func TestBundleConcurrentSensitivityUpdates(t *testing.T) {
	app := testBundle(t, seedSampleVault(t))
	o := propertyOverview(t, app)
	version := o.Version
	res := mustAction(t, app, "save_record", fmt.Sprintf(`{"version":%d,"template_id":"contact","fields":{"phone":"00012345678","purpose":"Work"}}`, version))
	var rec bundleReceipt
	if err := json.Unmarshal(res.Data, &rec); err != nil {
		t.Fatal(err)
	}
	version = rec.Version
	levels := []int{1, 2, 3, 1, 3, 2, 3, 1}
	startGate := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan int, len(levels))
	for i, level := range levels {
		wg.Add(1)
		go func(i, level int) {
			defer wg.Done()
			<-startGate
			params := fmt.Sprintf(`{"version":%d,"id":%q,"field":"phone","level":%d,"confirmed":%t}`, version, rec.ID, level, i%2 == 0)
			_, err := runAction(t, app, "update_sensitivity", params, testDeviceID)
			if err == nil {
				results <- level
				return
			}
			code := bundleErrorCode(err)
			if code != "conflict" && code != "confirmation_required" {
				results <- -1000
			} else {
				results <- -1
			}
		}(i, level)
	}
	close(startGate)
	wg.Wait()
	close(results)
	winners := 0
	winnerLevel := 0
	for level := range results {
		if level == -1000 {
			t.Fatal("unexpected sensitivity error")
		}
		if level > 0 {
			winners++
			winnerLevel = level
		}
	}
	if winners != 1 {
		t.Fatalf("%d sensitivity updates won, want 1", winners)
	}
	after := propertyOverview(t, app)
	if after.Version != version+1 {
		t.Fatalf("version %d, want %d", after.Version, version+1)
	}
	raw := queryData(t, app, "record", fmt.Sprintf(`{"id":%q}`, rec.ID))
	var detail bundleRecord
	if err := json.Unmarshal([]byte(raw), &detail); err != nil {
		t.Fatal(err)
	}
	for _, f := range detail.Fields {
		if f.Key == "phone" && int(f.Level) != winnerLevel {
			t.Fatalf("phone level %d, want winner %d", f.Level, winnerLevel)
		}
	}
}
