package extmgr

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

func ownerRecordsMux(m *Manager) *http.ServeMux {
	mux := http.NewServeMux()
	m.storageRoutes(mux)
	return mux
}

func ownerRecordsGet(mux *http.ServeMux, p principal, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/"+path, nil)
	r.Header.Set("X-Persona-Owner", "1")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), p)))
	return w
}

var recordsOwner = principal{Owner: true, Role: roleFull}

func TestOwnerRecordRoutesAreForTheOwnerOnly(t *testing.T) {
	_, backend, mux := storageRouteManager(t)
	for _, p := range []principal{{}, {ID: "fixture-phone", Role: roleFull}, {Owner: true, Extension: "fixture-storage-ui"},
		{ID: "fixture-paired", Role: roleFull, Paired: true}, {Role: roleAnswer}, {Role: roleExtension, Extension: "fixture-storage-ui"}} {
		for _, path := range []string{"records", "records/space?collection=entries", "records/space/export"} {
			if w := ownerRecordsGet(mux, p, "fixture-storage-ui/-/storage/"+path); w.Code != http.StatusForbidden {
				t.Fatalf("%+v reads %s: %d %s", p, path, w.Code, w.Body.String())
			}
		}
	}
	if backend.called != 0 {
		t.Fatal("a refused caller reached the store")
	}
}

// What the captures program stored stays readable and exportable after it is switched off and after it is uninstalled.
func TestOwnerExportsAnExtensionsRecordsAfterDisableAndUninstallPostgres(t *testing.T) {
	h := newRecordConsumerHarness(t, "captures", "../../../extensions/captures")
	const notes = 3
	for i := range notes {
		operation := "owner-export-000" + string(rune('1'+i))
		if _, err := h.action("inbox", `{"operation":"`+operation+`"}`, "save", map[string]string{"note": "note <" + operation + ">"}); err != nil {
			t.Fatal(err)
		}
	}
	h.stop()
	mux := ownerRecordsMux(h.manager)

	check := func(when string, retained bool) {
		t.Helper()
		w := ownerRecordsGet(mux, recordsOwner, "captures/-/storage/records")
		var list struct {
			Spaces []struct {
				ID          string `json:"id"`
				Retained    bool   `json:"retained"`
				Collections []struct {
					Name    string `json:"name"`
					Records int64  `json:"records"`
				} `json:"collections"`
			} `json:"spaces"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Spaces) != 1 || list.Spaces[0].Retained != retained {
			t.Fatalf("%s: list = %d %s", when, w.Code, w.Body.String())
		}
		base := "captures/-/storage/records/" + list.Spaces[0].ID

		texts, after, pages := map[string]bool{}, "0", 0
		for {
			w = ownerRecordsGet(mux, recordsOwner, base+"?collection=captures&limit=2&after="+after)
			var page struct {
				Records []ownerRecord `json:"records"`
				Next    string        `json:"next"`
				HasMore bool          `json:"has_more"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
				t.Fatalf("%s: page = %d %s", when, w.Code, w.Body.String())
			}
			pages++
			for _, record := range page.Records {
				var capture struct {
					Text string `json:"text"`
				}
				if err := json.Unmarshal(record.Data, &capture); err != nil || record.Collection != "captures" || record.Key == "" {
					t.Fatalf("%s: record = %+v, %v", when, record, err)
				}
				texts[capture.Text] = true
			}
			after = page.Next
			if !page.HasMore {
				break
			}
		}
		if len(texts) != notes || !texts["note <owner-export-0001>"] || pages != 2 {
			t.Fatalf("%s: %d pages read %v", when, pages, texts)
		}

		w = ownerRecordsGet(mux, recordsOwner, base+"/export")
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/x-ndjson") ||
			w.Header().Get("Content-Disposition") != `attachment; filename="captures-records.ndjson"` {
			t.Fatalf("%s: export = %d %v", when, w.Code, w.Header())
		}
		collections := map[string]int{}
		for line := range strings.Lines(w.Body.String()) {
			var record ownerRecord
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("%s: line %q: %v", when, line, err)
			}
			collections[record.Collection]++
		}
		if collections["captures"] != notes || collections["operations"] != notes {
			t.Fatalf("%s: exported %v", when, collections)
		}
		if one := ownerRecordsGet(mux, recordsOwner, base+"/export?collection=operations"); strings.Count(one.Body.String(), "\n") != notes {
			t.Fatalf("%s: one collection exported %q", when, one.Body.String())
		}
	}
	check("enabled", false)

	row := h.manager.extensions.reg.SnapshotExact("captures").Record
	row.Enabled = false
	if err := h.database.PutExtension(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	check("disabled", false)

	if err := h.manager.extensions.reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	installed := h.manager.extensions.reg.SnapshotExact("captures")
	if err := os.MkdirAll(installed.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installed.Dir, "persona-extension.json"), installed.Record.Manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.manager.extensions.reg.Uninstall(t.Context(), "captures", true, "owner"); err != nil {
		t.Fatal(err)
	}
	if h.manager.extensions.reg.SnapshotExact("captures") != nil {
		t.Fatal("the extension is still installed")
	}
	check("uninstalled", true)

	for path, want := range map[string]int{
		"captures/-/storage/records/missing?collection=captures": http.StatusNotFound,
		"captures/-/storage/records/missing/export":              http.StatusNotFound,
		"health/-/storage/records/missing/export":                http.StatusNotFound,
	} {
		if w := ownerRecordsGet(mux, recordsOwner, path); w.Code != want {
			t.Fatalf("%s = %d %s, want %d", path, w.Code, w.Body.String(), want)
		}
	}
}

func TestOwnerRecordQueriesAreChecked(t *testing.T) {
	_, _, mux := storageRouteManager(t)
	for _, path := range []string{"records/space", "records/space?collection=No", "records/space?collection=entries&limit=0",
		"records/space?collection=entries&limit=201", "records/space?collection=entries&after=-1", "records/space?collection=entries&after=01",
		"records/space/export?collection=No", "records/" + strings.Repeat("s", 81) + "/export"} {
		if w := ownerRecordsGet(mux, recordsOwner, "fixture-storage-ui/-/storage/"+path); w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", path, w.Code, w.Body.String())
		}
	}
}

// The store keeps bytes, not JSON: what is not JSON text is exported as base64, never dropped or altered.
func TestOwnerRecordKeepsEveryValue(t *testing.T) {
	for _, value := range []string{`{"a":"<b> & c"}`, `12345678901234567890`, `null`, ``, "plain text", "\"\xff\"", "\x00\x01"} {
		raw, err := encodeOwnerRecord("entries", extension.StorageRecord{Key: "k", Seq: 7, SortKey: []byte{1}, Data: []byte(value)})
		if err != nil {
			t.Fatal(err)
		}
		var record ownerRecord
		if err := json.Unmarshal(raw, &record); err != nil || record.Seq != "7" || record.SortKeyB64 != "AQ==" {
			t.Fatalf("%q: %s %v", value, raw, err)
		}
		got := string(record.Data)
		if record.DataB64 != nil {
			decoded, err := base64.StdEncoding.DecodeString(*record.DataB64)
			if err != nil {
				t.Fatal(err)
			}
			got = string(decoded)
		}
		if got != value {
			t.Fatalf("%q came back as %q in %s", value, got, raw)
		}
	}
}
