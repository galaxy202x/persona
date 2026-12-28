package shellread

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestGitHubQueryJqValidation(t *testing.T) {
	allowed := [][]string{
		{"pr", "list", "--json", "number", "--jq", ".[].number"},
		{"pr", "list", "--json", "number", "--jq", "- .[].owner"},
		{"pr", "list", "--json", "number,title", "--jq=.[0].title"},
		{"pr", "view", "42", "--json", "state", "-q", ".state"},
		{"pr", "view", "42", "--json", "state", "-q=.state"},
		{"pr", "view", "42", "--json", "state", `-q.state=="open"`},
		{"pr", "list", "--json", "number", "-dq", ".[].number"},
		{"pr", "list", "--json", "number", "-dq=.[].number"},
		{"pr", "list", "--json", "number", "-dq.[].number"},
		{"run", "list", "--json", "status", "--jq", `.[] | select(.status == "completed") | .status`},
		{"issue", "list", "--json", "title", "-q", `.[].title`},
		{"repo", "view", "--json", "name", "--jq", ".name"},
		{"search", "prs", "fix", "--json", "number", "-q", ".[].number"},
		{"project", "list", "--format", "json", "--jq", ".projects[].title"},
		{"cache", "list", "--json", "key", "-q", ".[].key"},
	}
	for _, args := range allowed {
		if !GitHubQuery(args) {
			t.Errorf("GitHubQuery(%q) = false, want true", args)
		}
	}

	refused := [][]string{
		{"pr", "list", "--json", "number", "--jq", "env"},
		{"pr", "list", "--json", "number", "--jq=env"},
		{"pr", "list", "--json", "number", "-q", "env"},
		{"pr", "list", "--json", "number", "-q=env"},
		{"pr", "list", "--json", "number", "-qenv"},
		{"pr", "list", "--json", "number", "-dq", "env"},
		{"pr", "list", "--json", "number", "-dq=env"},
		{"pr", "list", "--json", "number", "-dqenv"},
		{"pr", "view", "42", "--json", "state", "--jq", "$ENV"},
		{"pr", "view", "42", "--json", "state", "-q", "$ENV.GITHUB_TOKEN"},
		{"pr", "checks", "42", "--json", "name", "--jq", ".[] | select(env) | .name"},
		{"run", "view", "10", "--json", "status", "-q", `import "evil" as e; .`},
		{"run", "list", "--json", "status", "--jq", "env.GH_TOKEN"},
		{"issue", "list", "--json", "number", "--jq", "env"},
		{"repo", "view", "--json", "name", "-q", "$ENV"},
		{"search", "prs", "fix", "--json", "number", "--jq", "env"},
		{"release", "list", "--json", "tagName", "-q", "env"},
		{"workflow", "list", "--json", "name", "--jq", "env"},
		{"label", "list", "--json", "name", "-q", "env"},
		{"project", "list", "--format", "json", "--jq", "env"},
		{"cache", "list", "--json", "key", "-q", "env"},
		{"pr", "list", "--json", "number", "--jq"},
		{"pr", "list", "--json", "number", "--jq="},
		{"pr", "list", "--json", "number", "-q="},
		// auth status does not take --jq/--template/--json, so none of them may mask --show-token.
		{"auth", "status", "--jq", "--show-token"},
		{"auth", "status", "--template", "--show-token"},
		{"auth", "status", "--json", "--show-token"},
		// GraphQL path variants with dot segments must still be detected as GraphQL.
		{"api", "-X", "GET", "-f", "query={viewer{login}}", "graphql/."},
		{"api", "-X", "GET", "-f", "query={viewer{login}}", "https://api.github.com/graphql/./"},
	}
	for _, args := range refused {
		if GitHubQuery(args) {
			t.Errorf("GitHubQuery(%q) = true, want false", args)
		}
	}
}

func TestGitHubQueryJqSafetyProperty(t *testing.T) {
	subcmds := [][2]string{
		{"pr", "list"},
		{"pr", "view"},
		{"pr", "checks"},
		{"issue", "list"},
		{"run", "list"},
		{"run", "view"},
		{"repo", "view"},
		{"search", "prs"},
		{"release", "list"},
		{"workflow", "list"},
		{"label", "list"},
		{"project", "list"},
		{"cache", "list"},
	}
	safeExprs := []string{
		".",
		".[].number",
		`.[] | select(.state == "open") | .title`,
		`- .[].owner`,
		`{env: .state, count: length}`,
	}
	unsafeExprs := []string{
		"env",
		"$ENV",
		"$ENV.GITHUB_TOKEN",
		".[] | select(env) | .number",
		`"\(env.SECRET)"`,
		`import "m" as m; .`,
		`include "m"; .`,
		`load("x.yaml")`,
		"",
	}

	rapid.Check(t, func(rt *rapid.T) {
		sub := rapid.SampledFrom(subcmds).Draw(rt, "subcmd")
		isSafe := rapid.Bool().Draw(rt, "isSafe")
		var expr string
		if isSafe {
			expr = rapid.SampledFrom(safeExprs).Draw(rt, "safeExpr")
		} else {
			expr = rapid.SampledFrom(unsafeExprs).Draw(rt, "unsafeExpr")
		}
		form := rapid.IntRange(0, 4).Draw(rt, "form")
		args := []string{sub[0], sub[1]}
		switch form {
		case 0:
			args = append(args, "--jq", expr)
		case 1:
			args = append(args, "--jq="+expr)
		case 2:
			args = append(args, "-q", expr)
		case 3:
			args = append(args, "-q="+expr)
		case 4:
			if expr == "" || strings.HasPrefix(expr, "=") {
				args = append(args, "-q", expr)
			} else {
				args = append(args, "-q"+expr)
			}
		}
		got := GitHubQuery(args)
		if got != isSafe {
			rt.Fatalf("GitHubQuery(%q) = %v, want %v", args, got, isSafe)
		}
	})
}
