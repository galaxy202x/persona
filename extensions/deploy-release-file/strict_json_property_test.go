package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// TestStrictJSONSeededDecodeObservations exercises the strict ledger decoder across
// sixteen fixed seeds and a bounded set of structural mutations. It checks that
// every mutation class is actually observed after the call (anti-vacuity), and
// that accepted documents decode to the expected release entries.
func TestStrictJSONSeededDecodeObservations(t *testing.T) {
	const (
		seedBase   = 2026122800
		seedCount  = 16
		iterations = 48
		kindCount  = 16
	)
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	bs := string(rune(92))
	longS := string(rune(0x017f))

	kindCalls := make([]int, kindCount)
	var okCalls, malformedCalls, nullCalls, entriesObserved int

	for seedIdx := 0; seedIdx < seedCount; seedIdx++ {
		rng := rand.New(rand.NewSource(int64(seedBase + seedIdx)))
		for i := 0; i < iterations; i++ {
			kind := i % kindCount
			kindCalls[kind]++

			entries := make([]releaseEntry, 1+rng.Intn(2))
			for j := range entries {
				entries[j] = releaseEntry{
					Environment:     []string{"prod", "canary", " Prod "}[rng.Intn(3)],
					Repository:      []string{"gitlab.com/acme/svc", "gitlab.com/acme/other"}[rng.Intn(2)],
					RunningCommit:   []string{shaA, strings.ToUpper(shaA)}[rng.Intn(2)],
					RunningVersion:  "1.0." + strconv.Itoa(i%10),
					IncludedCommits: []string{shaA},
				}
			}
			entriesJSON, err := json.Marshal(entries)
			if err != nil {
				t.Fatalf("seed %d iter %d: marshal entries: %v", seedIdx, i, err)
			}
			base := `{"releases":` + string(entriesJSON) + `}`

			var (
				raw         []byte
				wantErr     error
				wantEntries int
			)
			switch kind {
			case 0:
				raw = []byte(base)
				wantEntries = len(entries)
			case 1:
				raw = []byte(" \n" + `{"meta":{"seed":` + strconv.Itoa(seedIdx) + `,"iter":` + strconv.Itoa(i) + `},"releases":` + string(entriesJSON) + `}` + "\t ")
				wantEntries = len(entries)
			case 2:
				raw = []byte(`{"releases":[],"releases":` + string(entriesJSON) + `}`)
				wantErr = errMalformedJSON
			case 3:
				raw = []byte(`{"releases":[],"` + bs + `u0072eleases":` + string(entriesJSON) + `}`)
				wantErr = errMalformedJSON
			case 4:
				raw = []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_commit":"` + shaA + `"}]}`)
				wantErr = errMalformedJSON
			case 5:
				raw = []byte(`{"RELEASES":` + string(entriesJSON) + `}`)
				wantErr = errMalformedJSON
			case 6:
				raw = []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_ver` + longS + `ion":"1.0"}]}`)
				wantErr = errMalformedJSON
			case 7:
				raw = []byte(`{"releases":null}`)
				wantErr = errMalformedJSON
			case 8:
				raw = []byte(`{"releases":[{"environment":null,"repository":"gitlab.com/acme/svc"}]}`)
				wantErr = errNullValue
			case 9:
				raw = []byte(base + `{"extra":1}`)
				wantErr = errMalformedJSON
			case 10:
				raw = []byte(`{"meta":"` + string([]byte{0xff}) + `","releases":[]}`)
				wantErr = errMalformedJSON
			case 11:
				raw = []byte(`{"meta":"a` + string([]byte{0x01}) + `b","releases":[]}`)
				wantErr = errMalformedJSON
			case 12:
				raw = []byte(`{"meta":12345678901234567890123456789012345678901234567890,"releases":` + string(entriesJSON) + `}`)
				wantEntries = len(entries)
			case 13:
				raw = []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":123456789012345678901234567890}]}`)
				wantErr = errMalformedJSON
			case 14:
				raw = []byte(`{"meta":` + strings.Repeat("[", maxJSONDepth+1) + `1` + strings.Repeat("]", maxJSONDepth+1) + `,"releases":[]}`)
				wantErr = errMalformedJSON
			case 15:
				raw = []byte(`{"meta":{"a":1,"a":2},"releases":` + string(entriesJSON) + `}`)
				wantErr = errMalformedJSON
			default:
				t.Fatalf("unexpected kind %d", kind)
			}

			doc, err := decodeLedger(context.Background(), raw)
			if wantErr != nil {
				if !errors.Is(err, wantErr) {
					t.Fatalf("seed %d iter %d kind %d: got err=%v, want %v", seedIdx, i, kind, err, wantErr)
				}
				if errors.Is(wantErr, errNullValue) {
					nullCalls++
				} else {
					malformedCalls++
				}
				continue
			}
			if err != nil {
				t.Fatalf("seed %d iter %d kind %d: unexpected err=%v", seedIdx, i, kind, err)
			}
			if len(doc.Releases) != wantEntries {
				t.Fatalf("seed %d iter %d kind %d: decoded %d releases, want %d", seedIdx, i, kind, len(doc.Releases), wantEntries)
			}
			if wantEntries > 0 && !reflect.DeepEqual(doc.Releases, entries) {
				t.Fatalf("seed %d iter %d kind %d: decoded releases %+v, want %+v", seedIdx, i, kind, doc.Releases, entries)
			}
			entriesObserved += len(doc.Releases)
			okCalls++
		}
	}

	totalCalls := 0
	for kind, count := range kindCalls {
		if count == 0 {
			t.Fatalf("anti-vacuity gate failed: mutation kind %d was never called", kind)
		}
		totalCalls += count
	}
	if totalCalls != seedCount*iterations {
		t.Fatalf("total calls = %d, want %d", totalCalls, seedCount*iterations)
	}
	if okCalls == 0 || malformedCalls == 0 || nullCalls == 0 || entriesObserved == 0 {
		t.Fatalf("anti-vacuity gate failed: ok=%d malformed=%d null=%d entries=%d", okCalls, malformedCalls, nullCalls, entriesObserved)
	}
}
