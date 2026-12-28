package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentSearchMatchesUnicodeCaseFoldedText(t *testing.T) {
	s, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c, err := s.CreateCase(createCaseInput{
		ChatID:   "oc_group_unicode",
		ChatName: "CAFÉ 值班群",
		Title:    "ÜBER 索引延迟",
		Severity: "P1",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{strings.ToLower("ÜBER"), strings.ToLower("CAFÉ")} {
		res, err := s.agentSearch(query)
		if err != nil {
			t.Fatalf("agentSearch(%q): %v", query, err)
		}
		hits, _ := res["hits"].([]map[string]any)
		found := false
		for _, hit := range hits {
			if hit["sessionKey"] == c.ID {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("agentSearch(%q) missed case %s: %+v", query, c.ID, res)
		}
	}
}
