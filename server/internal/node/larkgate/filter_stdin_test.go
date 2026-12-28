package larkgate

import (
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

func TestIsLarkFilterRejectsUnsafeTailEgrepColumnCutWC(t *testing.T) {
	gates := olGate("")
	dir := t.TempDir()

	unsafe := []struct {
		name  string
		words []string
		cmd   string
	}{
		{"tail file operand", []string{"tail", "-n", "+1", "/etc/passwd"}, `tail -n +1 /etc/passwd`},
		{"tail follow", []string{"tail", "-f", "/var/log/syslog"}, `tail -f /var/log/syslog`},
		{"tail follow long", []string{"tail", "--follow"}, `tail --follow`},
		{"tail bare file", []string{"tail", "/etc/passwd"}, `tail /etc/passwd`},
		{"egrep file operand", []string{"egrep", "root", "/etc/passwd"}, `egrep root /etc/passwd`},
		{"egrep pattern file", []string{"egrep", "-f", "/etc/passwd"}, `egrep -f /etc/passwd`},
		{"egrep long pattern file", []string{"egrep", "--file=/etc/passwd"}, `egrep --file=/etc/passwd`},
		{"egrep recursive", []string{"egrep", "-r", "secret"}, `egrep -r secret`},
		{"column file operand", []string{"column", "-t", "/etc/passwd"}, `column -t /etc/passwd`},
		{"column bare file", []string{"column", "/etc/passwd"}, `column /etc/passwd`},
		{"cut file operand", []string{"cut", "-d:", "-f1", "/etc/passwd"}, `cut -d: -f1 /etc/passwd`},
		{"cut long fields file", []string{"cut", "--fields=1", "/etc/passwd"}, `cut --fields=1 /etc/passwd`},
		{"cut end-of-options file", []string{"cut", "-f", "1", "--", "/etc/passwd"}, `cut -f 1 -- /etc/passwd`},
		{"cut unknown flag", []string{"cut", "--unknown", "-f1"}, `cut --unknown -f1`},
		{"wc files0-from equals", []string{"wc", "--files0-from=/etc/passwd"}, `wc --files0-from=/etc/passwd`},
		{"wc files0-from separate", []string{"wc", "--files0-from", "/etc/passwd"}, `wc --files0-from /etc/passwd`},
		{"wc files0-from abbrev", []string{"wc", "--fi=/etc/passwd"}, `wc --fi=/etc/passwd`},
		{"wc sensitive ssh key", []string{"wc", "-c", "~/.ssh/id_rsa"}, `wc -c ~/.ssh/id_rsa`},
		{"wc sensitive dotenv", []string{"wc", "-l", ".env"}, `wc -l .env`},
		{"wc sensitive hub json", []string{"wc", "-c", "~/.persona/hub.json"}, `wc -c ~/.persona/hub.json`},
		{"wc end-of-options dotenv", []string{"wc", "-l", "--", ".env"}, `wc -l -- .env`},
	}

	for _, tc := range unsafe {
		t.Run("unsafe/"+tc.name, func(t *testing.T) {
			if IsLarkFilter(tc.words) {
				t.Errorf("IsLarkFilter(%q) = true, want false", tc.words)
			}
			pipeline := `ex GET /health | ` + tc.cmd
			v := classifyLark(pipeline, gates, dir, nil)
			if !v.Other {
				t.Errorf("classifyLark(%q).Other = false, want true (%+v)", pipeline, v)
			}
			if larkLoneGateCall(pipeline, gates) {
				t.Errorf("larkLoneGateCall(%q) = true, want false", pipeline)
			}
			if larkFilterSubstitution(tc.cmd) {
				t.Errorf("larkFilterSubstitution(%q) = true, want false", tc.cmd)
			}
		})
	}

	benign := []struct {
		name  string
		words []string
		cmd   string
	}{
		{"tail count", []string{"tail", "-5"}, `tail -5`},
		{"tail lines plus", []string{"tail", "-n", "+2"}, `tail -n +2`},
		{"tail bytes", []string{"tail", "-c", "100"}, `tail -c 100`},
		{"tail reverse", []string{"tail", "-r"}, `tail -r`},
		{"egrep pattern", []string{"egrep", "-i", "foo|bar"}, `egrep -i 'foo|bar'`},
		{"egrep explicit regexp", []string{"egrep", "-e", "foo"}, `egrep -e foo`},
		{"column table", []string{"column", "-t", "-s", ","}, `column -t -s ,`},
		{"cut fields delimiter", []string{"cut", "-d:", "-f1,2"}, `cut -d: -f1,2`},
		{"cut long flags", []string{"cut", "--delimiter=,", "--fields", "2-3", "--only-delimited"}, `cut --delimiter=, --fields 2-3 --only-delimited`},
		{"cut chars", []string{"cut", "-c", "1-80"}, `cut -c 1-80`},
		{"wc stdin", []string{"wc", "-l"}, `wc -l`},
		{"wc safe file", []string{"wc", "-c", "/tmp/prd.txt"}, `wc -c /tmp/prd.txt`},
		{"wc explicit stdin dash", []string{"wc", "-l", "-"}, `wc -l -`},
	}

	for _, tc := range benign {
		t.Run("benign/"+tc.name, func(t *testing.T) {
			if !IsLarkFilter(tc.words) {
				t.Errorf("IsLarkFilter(%q) = false, want true", tc.words)
			}
		})
	}
}

func TestIsLarkFilterRejectsFileOperandsProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		path := rapid.SampledFrom([]string{
			"/etc/passwd",
			"/tmp/out.txt",
			"~/.ssh/id_rsa",
			".env",
			"notes.txt",
		}).Draw(t, "path")
		filter := rapid.SampledFrom([]string{"tail", "egrep", "column", "cut"}).Draw(t, "filter")
		var words []string
		switch filter {
		case "tail":
			n := rapid.IntRange(1, 50).Draw(t, "n")
			words = []string{"tail", "-n", fmt.Sprintf("+%d", n), path}
		case "egrep":
			pat := rapid.SampledFrom([]string{"foo", "a|b", "root"}).Draw(t, "pat")
			words = []string{"egrep", pat, path}
		case "column":
			words = []string{"column", "-t", path}
		case "cut":
			f := rapid.IntRange(1, 5).Draw(t, "field")
			words = []string{"cut", "-f", fmt.Sprint(f), path}
		}
		if IsLarkFilter(words) {
			t.Fatalf("IsLarkFilter(%q) = true, want false for file operand", words)
		}
	})
}
