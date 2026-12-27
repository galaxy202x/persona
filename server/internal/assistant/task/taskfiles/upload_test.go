package taskfiles_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskfiles"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUpload(t *testing.T) {
	data := bytes.Repeat([]byte("ab"), proto.UploadChunkBytes/2+1) // one chunk and two bytes
	for name, c := range map[string]struct {
		dest, fail string
		want       []string
	}{
		"whole":              {want: []string{"file.upload.begin", "file.upload.chunk", "file.upload.chunk", "file.upload.end"}},
		"to a place":         {dest: "terminal", want: []string{"file.upload.begin", "file.upload.chunk", "file.upload.chunk", "file.upload.end"}},
		"not begun":          {fail: "file.upload.begin", want: []string{"file.upload.begin"}},
		"broken on the way":  {fail: "file.upload.chunk", want: []string{"file.upload.begin", "file.upload.chunk", "file.upload.abort"}},
		"not finished there": {fail: "file.upload.end", want: []string{"file.upload.begin", "file.upload.chunk", "file.upload.chunk", "file.upload.end"}},
	} {
		var methods []string
		var got []byte
		path, err := taskfiles.Upload(t.Context(), func(_ context.Context, method string, params, result any) error {
			methods = append(methods, method)
			if method == c.fail {
				return errors.New("away")
			}
			raw, _ := json.Marshal(params)
			var p struct {
				Name, Dest string
				Size       int
				UploadID   string `json:"upload_id"`
				Offset     int
				Data       []byte
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
			switch method {
			case "file.upload.begin":
				if p.Name != "a.txt" || p.Size != len(data) || p.Dest != c.dest {
					t.Errorf("%s: began with %s", name, raw)
				}
				return json.Unmarshal([]byte(`{"upload_id":"u1"}`), result)
			case "file.upload.chunk":
				if p.Offset != len(got) {
					t.Errorf("%s: a chunk at %d after %d bytes", name, p.Offset, len(got))
				}
				got = append(got, p.Data...)
			case "file.upload.end":
				return json.Unmarshal([]byte(`{"path":"/tmp/a.txt"}`), result)
			}
			if p.UploadID != "u1" {
				t.Errorf("%s: %s for upload %q", name, method, p.UploadID)
			}
			return nil
		}, "a.txt", data, c.dest)
		if !slices.Equal(methods, c.want) || (err != nil) != (c.fail != "") {
			t.Errorf("%s: %q, %v", name, methods, err)
		}
		if err == nil && (path != "/tmp/a.txt" || !bytes.Equal(got, data)) {
			t.Errorf("%s: saved %d bytes at %q", name, len(got), path)
		}
	}
}
