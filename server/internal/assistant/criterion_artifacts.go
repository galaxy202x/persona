package assistant

import (
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func cleanCriterionArtifacts(t Todo, callerMachine string, input []assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error) {
	return cleanCriterionArtifactsForSession(t, callerMachine, "", input)
}

func cleanCriterionArtifactsForSession(t Todo, callerMachine, callerSession string, input []assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error) {
	baseDir := taskapp.ResolveAgentArtifactBase(callerMachine, callerSession, len(t.Agents), func(i int) (string, string, string, bool) {
		a := t.Agents[i]
		return a.MachineID, a.SessionID, a.Cwd, a.DismissedAt == nil && a.ReleasedAt == nil
	})
	return taskapp.CleanCriterionArtifactsWithBase(input, wireids.MachineID(callerMachine), baseDir, t.bindCriterionPRArtifact, func(machine wireids.MachineID) bool {
		return slices.ContainsFunc(t.Agents, func(agent TodoAgent) bool {
			return agent.MachineID == string(machine) && agent.DismissedAt == nil
		})
	})
}

func (t Todo) bindCriterionPRArtifact(a *assistantwire.CriterionArtifact) error {
	if m := ciPRURL.FindStringIndex(a.URL); m == nil || m[0] != 0 {
		return fmt.Errorf(`artifacts: pull-request URL required: kind "pr" takes a GitHub pull request (https://github.com/<owner>/<repo>/pull/<n>); put a merge request on another host in kind "url"`)
	}
	if a.HeadOid == "" {
		facts := slices.Clone(t.OtherPRs)
		if t.PRStatus != nil {
			facts = append(facts, *t.PRStatus)
		}
		for _, fact := range facts {
			if triageNormalizePRURL(fact.URL) == triageNormalizePRURL(a.URL) {
				a.HeadOid = fact.HeadOID
				break
			}
		}
	}
	if a.HeadOid == "" {
		return fmt.Errorf("head_oid required when no PR head has been observed for this URL: pass the 40-character head SHA in \"head_oid\", or put the pull-request link in report \"evidence\" or a kind \"url\" artifact")
	}
	return nil
}
