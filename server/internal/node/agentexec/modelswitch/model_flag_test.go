package modelswitch_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"pgregory.net/rapid"
)

func TestForwardedModelTerminatorAndShortEquals(t *testing.T) {
	t.Parallel()

	if err := modelswitch.ForwardedModel("claude", []string{"--model", "opus", "--", "--model=other", "-m", "other", "-m=other"}, "opus"); err != nil {
		t.Fatalf("prompt flags after -- must not conflict: %v", err)
	}
	if err := modelswitch.ForwardedModel("claude", []string{"-m=opus"}, "opus"); err != nil {
		t.Fatalf("-m=opus should satisfy ForwardedModel: %v", err)
	}
	if err := modelswitch.ForwardedModel("claude", []string{"-m=sonnet"}, "opus"); err == nil {
		t.Fatal("-m=sonnet must fail as conflicting model")
	}
	if err := modelswitch.ForwardedModel("claude", []string{"--model", "-m"}, "-m"); err != nil {
		t.Fatalf("value equal to -m must not be re-scanned as a second flag: %v", err)
	}
	if err := modelswitch.ForwardedModel("claude", []string{"--model", "--", "opus"}, "opus"); err == nil {
		t.Fatal("dangling --model before -- must not match")
	}
}

func TestModelArgShortEqualsAndDanglingSeparator(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"-m=value", []string{"-m=sonnet"}, "sonnet"},
		{"last -m= wins over --model", []string{"--model", "haiku", "-m=opus"}, "opus"},
		{"-m= after -- ignored", []string{"-m=sonnet", "--", "-m=opus"}, "sonnet"},
		{"dangling --model before -- does not consume --", []string{"--model", "--", "--model", "opus"}, ""},
		{"dangling -m before -- keeps earlier model", []string{"--model=haiku", "-m", "--", "-m", "opus"}, "haiku"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelswitch.ModelArg(tc.args); got != tc.want {
				t.Fatalf("ModelArg(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

func TestRapidModelArgAndForwardedModelBoundaries(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		model := rapid.StringMatching(`[a-z][a-z0-9._-]{0,12}`).Draw(rt, "model")
		other := model + "-other"
		form := rapid.IntRange(0, 3).Draw(rt, "form")

		var before []string
		switch form {
		case 0:
			before = []string{"--model", model}
		case 1:
			before = []string{"-m", model}
		case 2:
			before = []string{"--model=" + model}
		case 3:
			before = []string{"-m=" + model}
		}

		// Prompt words after "--" must never affect ModelArg or ForwardedModel.
		argv := append(append([]string{}, before...), "--", "--model", other, "-m", other, "--model="+other, "-m="+other)
		if got := modelswitch.ModelArg(argv); got != model {
			rt.Fatalf("ModelArg(%q) = %q, want %q", argv, got, model)
		}
		if err := modelswitch.ForwardedModel("claude", argv, model); err != nil {
			rt.Fatalf("ForwardedModel(%q, %q) = %v, want nil", argv, model, err)
		}
		if err := modelswitch.ForwardedModel("claude", argv, other); err == nil {
			rt.Fatalf("ForwardedModel(%q, %q) = nil, want conflict error", argv, other)
		}
	})
}
