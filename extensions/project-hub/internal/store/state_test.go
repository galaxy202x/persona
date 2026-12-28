package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPrivateAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	s, e := Load(dir)
	if e != nil {
		t.Fatal(e)
	}
	s.For("demo").Tracks = []Track{{ID: ID()}}
	if e = s.Save(dir); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "state.json")
	info, e := os.Stat(path)
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, e)
	}
	if e = os.WriteFile(path, []byte("{"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = Load(dir); e == nil {
		t.Fatal("损坏快照被接受")
	}
}

func TestMigrateV1AndRejectUnknownVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	seed := `{"Version":1,"Projects":{"":{"Membership":{},"Pending":[{"ID":"global"}]},"legacy":{"Settings":{"Policy":"red","Locked":true},"Membership":{"t":"tr"},"Tracks":[{"ID":"tr"}],"Records":[{"id":"r","node":"old"}],"Bindings":[{"Node":"old"}],"Jobs":[{"ID":"job"}],"Runs":[{"ID":"run"}],"Pending":[{"ID":"q"}],"Summary":"历史","SummaryMode":"结构化"}},"Receipts":{"removed:old":"legacy"},"Faults":{"old":3},"LastWarning":"过期"}`
	if err := os.WriteFile(path, []byte(seed), 0600); err != nil {
		t.Fatal(err)
	}
	s, e := Load(dir)
	if e != nil {
		t.Fatal(e)
	}
	p := s.Projects["legacy"]
	if s.Version != 2 || s.LastWarning != "" || s.NodeProject["t"] != "legacy" || s.NodeProject["old"] != "" || s.Receipts["removed:old"] != "legacy" || s.Faults["old"] != 3 || s.For("").Pending[0].ID != "global" || p.ID != "legacy" || p.Status != "active" || p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() || len(p.LinkedKBProjects)+len(p.ExternalRefs) != 0 || !p.Settings.Locked || p.Tracks[0].ID != "tr" || p.Membership["t"] != "tr" || p.Records[0].ID != "r" || p.Bindings[0].Node != "old" || p.Jobs[0].ID != "job" || p.Runs[0].ID != "run" || p.Pending[0].ID != "q" || p.Summary != "历史" || p.SummaryMode != "结构化" {
		t.Fatalf("迁移丢失：%+v", p)
	}
	again, e := Load(dir)
	if e != nil || Hash(again) != Hash(s) {
		t.Fatal("升级不幂等", e)
	}
	for i, bad := range []string{`{"Version":99,"Future":true}`, `{"Version":1,"Projects":{"a":{"Membership":{"x":"t"}},"b":{"Membership":{"x":"tr"}}}}`, `{"Version":2,"Projects":{},"NodeProject":{"x":"unknown"}}`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, e = Load(dir); e == nil {
			t.Fatal("接受了未知版本或冲突索引")
		}
		if i == 0 && s.Save(dir) == nil {
			t.Fatal("运行中覆盖了高版本")
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != bad {
			t.Fatal("拒绝读取后改写了文件", err)
		}
	}
}

// Seed directly with legacy JSON key names and verify field by field so new structs do not mask missing legacy fields.
func TestLegacyV2RoundTrip(t *testing.T) {
	for _, version := range []string{"0.2.x", "0.5.1"} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "state.json")
			extra := ""
			if version == "0.5.1" {
				extra = `,"layout":{"n":{"x":11,"y":20}},"waits":{"n":{"kind":"external","waiting_on":"评审"}},"agents":{"m/s":{"key":"m/s","machine":"m","session":"s","title":"会话"}},"relays":[{"id":"relay","from":"m/s","to":"m/t"}],"work_queue":[{"id":"item","status":"claimed","claimed_by":"m/s"}],"atc_slots":[{"id":"slot","max_slots":2}],"atc_queue":[{"id":"q","slot_id":"slot","prompt":"验证"}]`
			}
			seed := `{"Version":2,"NodeProject":{"n":"p"},"Receipts":{"key":"value"},"Faults":{"n":2},"Projects":{"p":{"ID":"p","Name":"项目","Status":"active","Goal":"目标","Dirs":["m:/repo"],"Settings":{"Policy":"yellow","Locked":true},"Tracks":[{"ID":"tr","Name":"主线"}],"Membership":{"n":"tr"},"Records":[{"id":"rec","title":"结论","column":"facts","content":"历史"}],"Bindings":[{"Node":"n","Session":"s"}],"Pending":[{"ID":"pr","Text":"确认"}],"Jobs":[{"ID":"job","Enabled":true}],"Runs":[{"ID":"run","Job":"job","Text":"正文"}],"KBSyncHistory":[{"ID":"kb","Before":{"goal":"旧目标"},"Fields":["goal"]}]` + extra + `}}}`
			if err := os.WriteFile(path, []byte(seed), 0600); err != nil {
				t.Fatal(err)
			}
			st, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			copy, err := st.Clone()
			if err != nil {
				t.Fatal(err)
			}
			if err = copy.Save(dir); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var old, got map[string]any
			if json.Unmarshal([]byte(seed), &old) != nil || json.Unmarshal(raw, &got) != nil {
				t.Fatal("无效 JSON")
			}
			var compare func(string, any, any)
			compare = func(path string, a, b any) {
				t.Helper()
				switch x := a.(type) {
				case map[string]any:
					y, ok := b.(map[string]any)
					if !ok {
						t.Fatal(path)
					}
					for k, v := range x {
						compare(path+"."+k, v, y[k])
					}
				case []any:
					y, ok := b.([]any)
					if !ok || len(x) != len(y) {
						t.Fatal(path)
					}
					for i, v := range x {
						compare(path, v, y[i])
					}
				default:
					if !reflect.DeepEqual(a, b) {
						t.Fatalf("%s: %v != %v", path, a, b)
					}
				}
			}
			compare("state", old, got)
			project := got["Projects"].(map[string]any)["p"].(map[string]any)
			if project["targets"] != nil || project["charter"] != nil || project["Jobs"].([]any)[0].(map[string]any)["preset"] != nil {
				t.Fatal("不应给旧项目写入额外配置")
			}
		})
	}
}
