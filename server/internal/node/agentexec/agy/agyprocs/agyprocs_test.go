package agyprocs

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

const (
	one = "aaaaaaaa-1111-4222-8333-444444444444"
	two = "bbbbbbbb-1111-4222-8333-444444444444"
)

func TestLookOf(t *testing.T) {
	agy := func(pid int, at int64, names ...string) process { return process{pid: pid, at: at, names: names} }
	command := func(pid, parent int, at int64, id string) process {
		return process{pid: pid, parent: parent, at: at, names: []string{"bash", "-c"}, conversation: id, known: true}
	}
	for name, tc := range map[string]struct {
		all  []process
		want look
	}{
		"nothing runs": {nil, look{Commands: map[string][]int64{}}},
		"the longest running agy counts, by its own name or by that of the program it is started with": {
			[]process{agy(1, 50, "bash"), agy(2, 30, "/opt/bin/agy.real"), agy(3, 20, "node", "/opt/bin/start-it"), agy(4, 40, "AGY.exe")},
			look{OldestAgy: &started{PID: 3, At: 20}, OldestUnplaced: &started{PID: 3, At: 20}, Commands: map[string][]int64{}}},
		"an agy that says which conversation it has does not count among those that do not": {
			[]process{{pid: 1, at: 10, names: []string{"agy"}, placed: true}, agy(2, 30, "agy"), agy(3, 20, "agy")},
			look{OldestAgy: &started{PID: 1, At: 10}, OldestUnplaced: &started{PID: 3, At: 20}, Commands: map[string][]int64{}}},
		"all that run say which conversation they have": {
			[]process{{pid: 1, at: 10, names: []string{"agy"}, placed: true}},
			look{OldestAgy: &started{PID: 1, At: 10}, Commands: map[string][]int64{}}},
		"a command is listed once, whatever it starts itself, each conversation by itself": {
			[]process{command(10, 1, 100, one), command(11, 10, 101, one), command(12, 11, 102, one), command(13, 10, 103, two), command(14, 1, 104, one)},
			look{Commands: map[string][]int64{one: {100, 104}, two: {103}}}},
		"what does not say whose it is is listed whatever started it": {
			[]process{command(1, 0, 5, ""), command(20, 1, 200, "")}, look{Commands: map[string][]int64{"": {5, 200}}}},
		"a script by the name of agy is a command too": {
			[]process{{pid: 30, parent: 1, at: 300, names: []string{"node", "agy_check.js"}, conversation: one, known: true}},
			look{OldestAgy: &started{PID: 30, At: 300}, OldestUnplaced: &started{PID: 30, At: 300}, Commands: map[string][]int64{one: {300}}}},
	} {
		if got := lookOf(tc.all, true, "/usr/local/bin/start-it"); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := lookOf([]process{command(10, 1, 100, one)}, false, "agy"); got.Commands != nil {
		t.Errorf("commands are claimed where they cannot be told: %+v", got)
	}
}

// start runs a program with env until the test ends.
func start(t *testing.T, env string, words ...string) *exec.Cmd {
	t.Helper()
	c := exec.Command(words[0], words[1:]...)
	c.Env = append(os.Environ(), env)
	c.SysProcAttr = osproc.GroupAttr() // what it starts itself ends with it
	if err := c.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = osproc.StopGroup(c.Process.Pid, true); _ = c.Process.Kill(); _ = c.Wait() })
	return c
}

func written(t *testing.T, program string) (l look) {
	t.Helper()
	var out bytes.Buffer
	if err := Write(&out, program); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	again, deadline := time.NewTicker(50*time.Millisecond), time.After(10*time.Second)
	defer again.Stop()
	for !ok() {
		select {
		case <-again.C:
		case <-deadline:
			t.Fatal(what)
		}
	}
}

const sleeps = "AGYPROCS_TEST_SLEEPS="

// On the real system: a program by the name that Antigravity is started with. It is this test itself, since a sleep that
// is one program for many commands does not run under another name.
func TestWriteFindsTheProgram(t *testing.T) {
	if os.Getenv(strings.TrimSuffix(sleeps, "=")) != "" {
		<-t.Context().Done() // until it is killed, or its own time is up
		return
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if Write(&bytes.Buffer{}, "agy") == nil {
			t.Fatal("something is claimed where nothing is known")
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "started-as")
	if err := os.Symlink(self, program); err != nil {
		t.Fatal(err)
	}
	agy := start(t, sleeps+"1", program, "-test.run=^TestWriteFindsTheProgram$", "-test.timeout=1m")
	eventually(t, "it is not found", func() bool {
		all, commands, err := read()
		if err != nil {
			return false
		}
		if commands != (runtime.GOOS == "linux") {
			t.Fatalf("commands %v", commands)
		}
		own := slices.IndexFunc(all, func(p process) bool { return p.pid == agy.Process.Pid && p.names[0] == program })
		oldest := written(t, program).OldestAgy // or an older one, such as this test by its own name
		return own >= 0 && oldest != nil && oldest.At <= all[own].at && isAgy(all[own].names[:1], program)
	})
}

// BenchmarkWrite is one scan, without the start of the program that does it.
func BenchmarkWrite(b *testing.B) {
	for b.Loop() {
		if err := Write(&bytes.Buffer{}, "agy"); err != nil {
			b.Skip(err)
		}
	}
}
