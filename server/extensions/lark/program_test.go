package larkext

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
)

// The candidate asks for no permission, start or setting, and claims no ID that the Lark module, larkx or
// feishu-sidebar holds.
func TestManifestAsksForNothing(t *testing.T) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(Manifest, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"permissions", "activation_events", "configuration", "replaces"} {
		if m[key] != nil {
			t.Errorf("the manifest declares %s: %s", key, m[key])
		}
	}
	var contributes map[string][]struct {
		ID        string `json:"id"`
		Placement string `json:"placement"`
	}
	if err := json.Unmarshal(m["contributes"], &contributes); err != nil {
		t.Fatal(err)
	}
	pages := contributes["ui"]
	if len(contributes) != 1 || len(pages) != 1 || pages[0].ID != statusPage || pages[0].Placement != "extension_page" {
		t.Fatalf("contributes %s, want only the status page", m["contributes"])
	}
}

func TestProgramFollowsTheProtocol(t *testing.T) {
	exttest.Check(t, Manifest, exttest.Serve(t, Program()))
}

func TestStatusSpeaksTheReadersLanguage(t *testing.T) {
	said := map[string]bool{}
	for _, locale := range []string{"en-US", "zh-Hans-CN", "ja-JP"} {
		text := status(locale)
		if text == "" || said[text] {
			t.Errorf("%s: %q is empty or repeats another language", locale, text)
		}
		said[text] = true
	}
	if got := status("fr"); got != status("en") {
		t.Errorf("an unknown language got %q, want English", got)
	}
}

// The standalone program answers that it is not enabled, opens no socket and leaves no file behind.
func TestStandaloneProgramOnlyReports(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lark")
	if out, err := exec.Command("go", "build", "-o", bin, "./cmd/lark").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PERSONA_HOME=" + home, "TMPDIR=" + home}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	answers := bufio.NewScanner(stdout)
	ask := func(frame string) string {
		t.Helper()
		if _, err := fmt.Fprintln(stdin, frame); err != nil {
			t.Fatal(err)
		}
		if !answers.Scan() {
			t.Fatalf("no answer to %s: %v", frame, answers.Err())
		}
		return answers.Text()
	}
	if got := ask(`{"id":"1","method":"initialize","params":{"protocol":1}}`); strings.Contains(got, `"error"`) {
		t.Fatalf("initialize: %s", got)
	}
	got := ask(`{"id":"2","method":"ui.render","params":{"contribution":"status","placement":"extension_page","ui_version":1,"locale":"en"}}`)
	if !strings.Contains(got, status("en")) {
		t.Fatalf("the status page answered %s, want %q", got, status("en"))
	}
	if runtime.GOOS == "linux" {
		fds := fmt.Sprintf("/proc/%d/fd", cmd.Process.Pid)
		open, err := os.ReadDir(fds)
		if err != nil {
			t.Fatal(err)
		}
		for _, fd := range open {
			if to, _ := os.Readlink(filepath.Join(fds, fd.Name())); strings.HasPrefix(to, "socket:") {
				t.Errorf("fd %s is a socket", fd.Name())
			}
		}
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("exit: %v", err)
	}
	if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
		t.Fatalf("the program left %v (%v)", left, err)
	}
}

// The whole module, shared rules included, stays free of the server's packages and of other extensions.
func TestModuleImportsNoServerPackage(t *testing.T) {
	const repo, own, sdk = "github.com/nwverse/persona/", "github.com/nwverse/persona/server/extensions/lark", "github.com/nwverse/persona/sdk/go/"
	err := filepath.WalkDir(".", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			name, _ := strconv.Unquote(imp.Path.Value)
			allowed := []bool{!strings.HasPrefix(name, repo), name == own, strings.HasPrefix(name, own+"/"), strings.HasPrefix(name, sdk)}
			if !slices.Contains(allowed, true) {
				t.Errorf("%s imports %s", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
