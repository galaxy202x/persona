package personaltodos

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

type editCapturePort struct {
	modapi.PersonalTodoPort
	called bool
	got    modapi.PersonalTodoEdit
}

func (p *editCapturePort) Edit(_ context.Context, id modapi.PersonalTodoID, in modapi.PersonalTodoEdit) (modapi.PersonalTodo, error) {
	p.called = true
	p.got = in
	return modapi.PersonalTodo{ID: id, Title: "ok"}, nil
}

func TestEditRejectsNegativeZeroAndMalformedExpectedVersion(t *testing.T) {
	for _, raw := range []string{"-0", " -0 ", "-1", "null", "0.5", "1e2", `"0"`, "true", "9223372036854775808"} {
		t.Run(raw, func(t *testing.T) {
			port := &editCapturePort{}
			_, mux := newScopeProbeHost(t, port)
			body := `{"title":"Changed","expected_version":` + raw + `}`
			req := httptest.NewRequest(http.MethodPatch, modapi.PersonalTodosPath+"/items/t1", bytes.NewBufferString(body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected_version=%s: got status %d body %s, want 400", raw, rec.Code, rec.Body.String())
			}
			if port.called {
				t.Fatalf("expected_version=%s: Edit was called despite invalid guard", raw)
			}
		})
	}
}

func TestEditParsesValidAndOmittedExpectedVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want *int64
	}{
		{"omitted", `{"title":"Changed"}`, nil},
		{"zero", `{"title":"Changed","expected_version":0}`, new(int64(0))},
		{"padded_zero", `{"title":"Changed","expected_version": 0 }`, new(int64(0))},
		{"positive", `{"title":"Changed","expected_version":42}`, new(int64(42))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := &editCapturePort{}
			_, mux := newScopeProbeHost(t, port)
			req := httptest.NewRequest(http.MethodPatch, modapi.PersonalTodosPath+"/items/t1", bytes.NewBufferString(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("got status %d body %s, want 200", rec.Code, rec.Body.String())
			}
			if !port.called {
				t.Fatal("Edit was not called")
			}
			if (tc.want == nil) != (port.got.ExpectedVersion == nil) {
				t.Fatalf("ExpectedVersion=%v, want %v", port.got.ExpectedVersion, tc.want)
			}
			if tc.want != nil && *port.got.ExpectedVersion != *tc.want {
				t.Fatalf("ExpectedVersion=%d, want %d", *port.got.ExpectedVersion, *tc.want)
			}
		})
	}
}

func TestEditRejectsDuplicateExpectedVersionKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"exact_duplicate", `{"title":"Changed","expected_version":0,"expected_version":1}`},
		{"same_value_duplicate", `{"title":"Changed","expected_version":0,"expected_version":0}`},
		{"case_variant", `{"title":"Changed","expected_version":0,"Expected_Version":1}`},
		{"upper_and_lower", `{"title":"Changed","EXPECTED_VERSION":1,"expected_version":1}`},
		{"escaped_key", `{"title":"Changed","expected_version":0,"\u0065xpected_version":1}`},
		{"duplicate_with_null", `{"title":"Changed","expected_version":0,"expected_version":null}`},
		{"null_then_valid", `{"title":"Changed","expected_version":null,"expected_version":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := &editCapturePort{}
			_, mux := newScopeProbeHost(t, port)
			req := httptest.NewRequest(http.MethodPatch, modapi.PersonalTodosPath+"/items/t1", bytes.NewBufferString(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("body=%s: got status %d body %s, want 400", tc.body, rec.Code, rec.Body.String())
			}
			if port.called {
				t.Fatalf("body=%s: Edit was called despite duplicate expected_version", tc.body)
			}
		})
	}
}

func TestEditRejectsOversizedBodyWith413(t *testing.T) {
	port := &editCapturePort{}
	_, mux := newScopeProbeHost(t, port)
	body := append([]byte(`{"notes":"`), bytes.Repeat([]byte("a"), 4<<20)...)
	body = append(body, `"}`...)
	req := httptest.NewRequest(http.MethodPatch, modapi.PersonalTodosPath+"/items/t1", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got status %d, want 413", rec.Code)
	}
	if port.called {
		t.Fatal("Edit was called on oversized body")
	}
}

func drawExpectedVersionKey(rt *rapid.T, idx int) string {
	const base = "expected_version"
	var b strings.Builder
	for i := 0; i < len(base); i++ {
		ch := base[i]
		if ch >= 'a' && ch <= 'z' && rapid.Bool().Draw(rt, fmt.Sprintf("upper_%d_%d", idx, i)) {
			ch -= 'a' - 'A'
		}
		if rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("esc_%d_%d", idx, i)) == 0 {
			if rapid.Bool().Draw(rt, fmt.Sprintf("hex_upper_%d_%d", idx, i)) {
				fmt.Fprintf(&b, `\u%04X`, ch)
			} else {
				fmt.Fprintf(&b, `\u%04x`, ch)
			}
		} else {
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func drawExpectedVersionValue(rt *rapid.T, idx int) (raw string, valid bool, want int64) {
	kind := rapid.SampledFrom([]string{
		"zero", "max_int64", "positive", "neg_zero", "negative",
		"null", "float", "sci", "overflow", "non_number",
	}).Draw(rt, fmt.Sprintf("kind_%d", idx))
	switch kind {
	case "zero":
		raw, valid, want = "0", true, 0
	case "max_int64":
		raw, valid, want = strconv.FormatInt(math.MaxInt64, 10), true, math.MaxInt64
	case "positive":
		want = rapid.Int64Range(1, math.MaxInt64-1).Draw(rt, fmt.Sprintf("pos_%d", idx))
		raw, valid = strconv.FormatInt(want, 10), true
	case "neg_zero":
		raw = "-0"
	case "negative":
		v := rapid.Int64Range(math.MinInt64, -1).Draw(rt, fmt.Sprintf("neg_%d", idx))
		raw = strconv.FormatInt(v, 10)
	case "null":
		raw = "null"
	case "float":
		raw = rapid.SampledFrom([]string{"0.5", "1.0", "0.0"}).Draw(rt, fmt.Sprintf("float_%d", idx))
	case "sci":
		raw = rapid.SampledFrom([]string{"1e2", "1E0", "0e0", "1e-1"}).Draw(rt, fmt.Sprintf("sci_%d", idx))
	case "overflow":
		raw = rapid.SampledFrom([]string{"9223372036854775808", "18446744073709551616"}).Draw(rt, fmt.Sprintf("ovf_%d", idx))
	case "non_number":
		raw = rapid.SampledFrom([]string{`"0"`, `"42"`, "true", "false", "{}", "[]"}).Draw(rt, fmt.Sprintf("nonnum_%d", idx))
	}
	padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, fmt.Sprintf("padL_%d", idx))
	padR := rapid.SampledFrom([]string{"", " ", "\n"}).Draw(rt, fmt.Sprintf("padR_%d", idx))
	return padL + raw + padR, valid, want
}

func TestRapidEditExpectedVersionInvariants(t *testing.T) {
	port := &editCapturePort{}
	_, mux := newScopeProbeHost(t, port)
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 3).Draw(rt, "count")
		fields := []string{`"title":"Changed"`}
		if rapid.Bool().Draw(rt, "with_notes") {
			fields = append(fields, `"notes":"note"`)
		}
		var soleValid bool
		var soleWant int64
		for i := 0; i < count; i++ {
			key := drawExpectedVersionKey(rt, i)
			raw, valid, want := drawExpectedVersionValue(rt, i)
			if i == 0 {
				soleValid, soleWant = valid, want
			}
			pos := rapid.IntRange(0, len(fields)).Draw(rt, fmt.Sprintf("pos_%d", i))
			entry := fmt.Sprintf(`"%s":%s`, key, raw)
			fields = append(fields, "")
			copy(fields[pos+1:], fields[pos:])
			fields[pos] = entry
		}
		body := "{" + strings.Join(fields, ",") + "}"

		port.called = false
		port.got = modapi.PersonalTodoEdit{}
		req := httptest.NewRequest(http.MethodPatch, modapi.PersonalTodosPath+"/items/t1", strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		wantOK := count == 0 || (count == 1 && soleValid)
		if !wantOK {
			if rec.Code != http.StatusBadRequest {
				rt.Fatalf("body=%s: status=%d body=%q, want 400", body, rec.Code, rec.Body.String())
			}
			if port.called {
				rt.Fatalf("body=%s: Edit was called despite invalid expected_version", body)
			}
			return
		}
		if rec.Code != http.StatusOK {
			rt.Fatalf("body=%s: status=%d body=%q, want 200", body, rec.Code, rec.Body.String())
		}
		if !port.called {
			rt.Fatalf("body=%s: Edit was not called", body)
		}
		if count == 0 {
			if port.got.ExpectedVersion != nil {
				rt.Fatalf("body=%s: ExpectedVersion=%d, want nil", body, *port.got.ExpectedVersion)
			}
		} else if port.got.ExpectedVersion == nil || *port.got.ExpectedVersion != soleWant {
			rt.Fatalf("body=%s: ExpectedVersion=%v, want %d", body, port.got.ExpectedVersion, soleWant)
		}
	})
}
