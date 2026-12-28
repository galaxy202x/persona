package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAuditTargetRedactsLongUserInfoBeforeClipping(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"resource_drive_id":"driveR"}`))
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[]}`))
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	secret := "supersecret" + strings.Repeat("z", 250)
	path := "https://user:" + secret + "@host.example/x"
	raw := []byte(fmt.Sprintf(`{"path":%q}`, path))
	if _, err := a.callTool(context.Background(), "personaalipan_ls", raw, false); err != nil {
		t.Fatal(err)
	}
	recs := a.audit.tail(1)
	if len(recs) != 1 {
		t.Fatalf("audit records=%d want 1", len(recs))
	}
	if strings.Contains(recs[0].Target, "supersecret") {
		t.Fatalf("audit target leaked clipped URL password: %s", recs[0].Target)
	}
	if !strings.Contains(recs[0].Target, "host.example") {
		t.Fatalf("audit target lost host after redaction: %s", recs[0].Target)
	}
}
