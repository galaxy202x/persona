package prompts

// OpeningSkill is one skill of a conversation's frozen skill list: its name, its description on one line and the
// absolute path of the SKILL.md its instructions are read from.
type OpeningSkill struct{ Name, Description, Path string }

// RenderOpeningSkills is the skill section of a conversation's opening record (assistant/opening_skills), for a runtime
// whose own listing would change under an open conversation; "" without skills.
func RenderOpeningSkills(skills []OpeningSkill) string {
	if len(skills) == 0 {
		return ""
	}
	return render("assistant/opening_skills", skills)
}
