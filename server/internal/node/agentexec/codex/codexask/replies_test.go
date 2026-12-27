package codexask

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestUserInputDecisionMultiSelectAndElicitation(t *testing.T) {
	multiReq := &RemoteRequest{
		Questions: []RemoteQuestion{
			{
				ID:          "q1",
				MultiSelect: true,
				Options: []proto.QuestionOption{
					{Label: "Alpha"},
					{Label: "Beta"},
					{Label: "Gamma"},
				},
			},
		},
	}

	// Sparse/whitespace segments between commas or newlines must be dropped, not emitted as "".
	got, ok := UserInputDecision(multiReq, proto.IxQuestion, proto.Resolution{
		Answers: map[string]string{"q1": "Alpha,  , Beta\n  \nGamma"},
	})
	if !ok {
		t.Fatal("UserInputDecision(multi-select with blank segments) = ok false, want true")
	}
	want := []string{"Alpha", "Beta", "Gamma"}
	if !slices.Equal(got.Answers["q1"].Answers, want) {
		t.Fatalf("Answers[q1] = %q, want %q", got.Answers["q1"].Answers, want)
	}

	// Delimiter/whitespace-only multi-select input must NOT be accepted for a required question.
	if got, ok := UserInputDecision(multiReq, proto.IxQuestion, proto.Resolution{
		Answers: map[string]string{"q1": " , \n , "},
	}); ok {
		t.Fatalf("UserInputDecision(delimiter-only required) = (%+v, true), want ok=false", got)
	}

	// Optional freeform multi-select with delimiter-only input skips cleanly instead of sending [""].
	optMultiReq := &RemoteRequest{
		Questions: []RemoteQuestion{
			{ID: "opt", MultiSelect: true, IsOther: true},
		},
	}
	got, ok = UserInputDecision(optMultiReq, proto.IxQuestion, proto.Resolution{
		Action:  "accept",
		Answers: map[string]string{"opt": " , "},
	})
	if !ok {
		t.Fatal("UserInputDecision(optional multi-select delimiter-only with accept) = ok false, want true")
	}
	if _, exists := got.Answers["opt"]; exists {
		t.Fatalf("optional delimiter-only question should be omitted, got %+v", got.Answers["opt"])
	}

	// Blank entries in res.Options are stripped; all-blank res.Options falls back to Answers.
	got, ok = UserInputDecision(multiReq, proto.IxQuestion, proto.Resolution{
		Options: []string{"Alpha", "  ", "", "Beta"},
	})
	if !ok || !slices.Equal(got.Answers["q1"].Answers, []string{"Alpha", "Beta"}) {
		t.Fatalf("UserInputDecision(res.Options with blanks) = (%+v, %v), want [Alpha Beta]", got, ok)
	}
	got, ok = UserInputDecision(multiReq, proto.IxQuestion, proto.Resolution{
		Options: []string{" ", ""},
		Answers: map[string]string{"q1": "Gamma"},
	})
	if !ok || !slices.Equal(got.Answers["q1"].Answers, []string{"Gamma"}) {
		t.Fatalf("UserInputDecision(all-blank res.Options fallback) = (%+v, %v), want [Gamma]", got, ok)
	}

	// IxElicitation falls back to res.Values[q.ID] when res.Content is nil or missing q.ID,
	// while still preferring non-empty res.Content[q.ID].
	elicitReq := &RemoteRequest{
		Questions: []RemoteQuestion{{ID: "token"}},
	}
	got, ok = UserInputDecision(elicitReq, proto.IxElicitation, proto.Resolution{
		Action: "accept",
		Values: map[string]string{"token": "from-values"},
	})
	if !ok || !slices.Equal(got.Answers["token"].Answers, []string{"from-values"}) {
		t.Fatalf("UserInputDecision(IxElicitation Values fallback) = (%+v, %v), want [from-values]", got, ok)
	}
	got, ok = UserInputDecision(elicitReq, proto.IxElicitation, proto.Resolution{
		Action:  "accept",
		Values:  map[string]string{"token": "from-values"},
		Content: map[string]any{"token": "from-content"},
	})
	if !ok || !slices.Equal(got.Answers["token"].Answers, []string{"from-content"}) {
		t.Fatalf("UserInputDecision(IxElicitation Content precedence) = (%+v, %v), want [from-content]", got, ok)
	}
}

func TestUserInputDecisionMultiSelectRapid(t *testing.T) {
	req := &RemoteRequest{
		Questions: []RemoteQuestion{
			{
				ID:          "q1",
				MultiSelect: true,
				Options: []proto.QuestionOption{
					{Label: "OptA"},
					{Label: "OptB"},
					{Label: "OptC"},
				},
			},
		},
	}

	rapid.Check(t, func(t *rapid.T) {
		tokens := rapid.SliceOfN(
			rapid.SampledFrom([]string{"OptA", "OptB", "OptC", "", " ", "  ", "\t"}),
			1, 8,
		).Draw(t, "tokens")
		sep := rapid.SampledFrom([]string{",", ", ", "\n", " , \n "}).Draw(t, "sep")
		raw := strings.Join(tokens, sep)

		var expected []string
		for _, tok := range tokens {
			if tr := strings.TrimSpace(tok); tr != "" {
				expected = append(expected, tr)
			}
		}

		got, ok := UserInputDecision(req, proto.IxQuestion, proto.Resolution{
			Answers: map[string]string{"q1": raw},
		})
		if len(expected) == 0 {
			if ok {
				t.Fatalf("delimiter/whitespace-only multi-select %q unexpectedly succeeded: %+v", raw, got)
			}
			return
		}
		if !ok {
			t.Fatalf("non-empty multi-select %q unexpectedly failed", raw)
		}
		for _, item := range got.Answers["q1"].Answers {
			if item == "" || strings.TrimSpace(item) != item {
				t.Fatalf("multi-select %q produced untrimmed/blank item %q in %q", raw, item, got.Answers["q1"].Answers)
			}
		}
		if !slices.Equal(got.Answers["q1"].Answers, expected) {
			t.Fatalf("multi-select %q = %q, want %q", raw, got.Answers["q1"].Answers, expected)
		}
	})
}
