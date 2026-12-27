package cardpolicy

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// ruleActions are the only actions a rule is ever suggested for: deploy-production, send, delete and spend cannot be
// undone or are seen by others, and stay asked each time.
var ruleActions = []string{"merge", "push", "deploy-test"}

var ruleActionNames = map[string]string{
	"merge": "merge", "push": "push", "deploy-test": "deploy-test", "deploy to test": "deploy-test",
	"合并": "merge", "推送": "push", "部署测试": "deploy-test", "部署到测试": "deploy-test", // i18n-ignore: matched option labels
	"マージ": "merge", "プッシュ": "push", // i18n-ignore: matched option labels
}

// ruleActionLabel is an option that is the action and nothing else ("Merge", "Merge the PR now", "Deploy to test").
var ruleActionLabel = lazyre.New(`(?i)^(merge|push|deploy-test|deploy to test|合并|推送|部署测试|部署到测试|マージ|プッシュ)(?:\s*(?:it|now|(?:the |this )?(?:pr|branch|changes)|现在))*[.!。！]?$`) // i18n-ignore: matched option labels

// ruleNever: words that put a decision out of reach of a rule whatever its option says.
var ruleNever = lazyre.New(`(?i)force|prod|delete|remove|send|spend|pay|release|publish|生产|线上|强制|删除|发送|花钱|付款|发布|本番|強制|削除|送信|支払|公開`) // i18n-ignore: matched decision text

var ruleRecommendedSuffix = lazyre.New(`(?i)\s*[（(]\s*(?:recommended|推荐|おすすめ)\s*[)）]$`) // i18n-ignore: matched option labels

var (
	ruleYes = []string{"yes", "continue", "approve", "proceed", "是", "继续", "批准", "はい", "続行"} // i18n-ignore: matched option labels
	ruleNo  = []string{"no", "not now", "cancel", "否", "暂不", "取消", "いいえ", "キャンセル"}           // i18n-ignore: matched option labels
)

// RuleAction reads an answer as a go-ahead for one of ruleActions: a plain confirmation of the action ("Merge the PR
// now?", standingRequest) answered Yes or No, or a decision's option that is the action itself. ok false: the answer
// is about something else, or about something a rule never covers; yes false: the owner said no to the action.
func RuleAction(question, choice string) (action string, yes, ok bool) {
	question = strings.TrimSpace(question)
	choice = strings.ToLower(strings.TrimSpace(ruleRecommendedSuffix.ReplaceAllString(strings.TrimSpace(choice), "")))
	if m := StandingRequestSubmatch(question); len(m) > 0 {
		action = ruleActionNames[strings.ToLower(m[1])]
		switch {
		case !slices.Contains(ruleActions, action):
			return "", false, false
		case slices.Contains(ruleYes, choice):
			return action, true, true
		case slices.Contains(ruleNo, choice):
			return action, false, true
		}
		return "", false, false
	}
	m := ruleActionLabel.FindStringSubmatch(choice)
	if len(m) == 0 || ruleNever.MatchString(question) {
		return "", false, false
	}
	return ruleActionNames[strings.ToLower(m[1])], true, true
}

// RuleSameAnswer says whether choice is the option recommend named, whichever of them carries "(recommended)".
func RuleSameAnswer(choice, recommend string) bool {
	norm := func(v string) string {
		return strings.ToLower(strings.TrimSpace(ruleRecommendedSuffix.ReplaceAllString(strings.TrimSpace(v), "")))
	}
	return norm(choice) != "" && norm(choice) == norm(recommend)
}

// RuleStandingConditions are the conditions a suggested grant carries: a merge waits for green checks and a clean
// merge, both checked at run time (standingConditions); push and deploy-test carry none.
func RuleStandingConditions(action string) []string {
	if action == "merge" {
		return []string{"ci_green", "no_conflicts"}
	}
	return []string{}
}
