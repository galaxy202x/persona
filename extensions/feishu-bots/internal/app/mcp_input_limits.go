package app

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

func invalidToolArg(message string) error {
	return &ext.Error{Code: "invalid", Message: message}
}

func validateMaxRunes(field, value string, maxRunes int) error {
	if utf8.RuneCountInString(value) > maxRunes {
		return invalidToolArg(fmt.Sprintf("%s exceeds maximum length %d", field, maxRunes))
	}
	return nil
}

func validateRequiredID(field, raw string) error {
	id := strings.TrimSpace(raw)
	if id == "" {
		return invalidToolArg(field + " is required")
	}
	return validateMaxRunes(field, id, 48)
}

func validateOptionalID(field, raw string) error {
	return validateMaxRunes(field, strings.TrimSpace(raw), 48)
}

func validateKeywordList(field string, values []string, maxItems, maxItemRunes int) error {
	if len(values) > maxItems {
		return invalidToolArg(fmt.Sprintf("%s exceeds maximum items %d", field, maxItems))
	}
	for _, value := range values {
		if err := validateMaxRunes(field, value, maxItemRunes); err != nil {
			return err
		}
	}
	return nil
}

func validateOptionalStringPtr(field string, value *string, maxRunes int) error {
	if value == nil {
		return nil
	}
	return validateMaxRunes(field, *value, maxRunes)
}

func validateUpsertBotInput(in *upsertBotToolInput) error {
	if err := validateRequiredID("bot_id", in.BotID); err != nil {
		return err
	}
	checks := []struct {
		field string
		value *string
		max   int
	}{
		{"name", in.Name, 80},
		{"app_id", in.AppID, 80},
		{"owner_open_id", in.OwnerOpenID, 80},
		{"system_prompt", in.SystemPrompt, 16000},
		{"space", in.Space, 64},
		{"launcher", in.Launcher, 64},
		{"machine_id", in.MachineID, 64},
		{"meeting_greeting", in.MeetingGreeting, 400},
		{"meeting_summary_prompt", in.MeetingSummaryPrompt, 4000},
		{"meeting_summary_chat_id", in.MeetingSummaryChatID, 128},
		{"meeting_space", in.MeetingSpace, 64},
		{"meeting_launcher", in.MeetingLauncher, 64},
		{"meeting_model", in.MeetingModel, 128},
		{"meeting_ack_reaction", in.MeetingAckReaction, 64},
	}
	for _, check := range checks {
		if err := validateOptionalStringPtr(check.field, check.value, check.max); err != nil {
			return err
		}
	}
	for _, list := range []struct {
		field  string
		values []string
	}{
		{"meeting_title_keywords", in.MeetingTitleKeywords},
		{"meeting_exclude_keywords", in.MeetingExcludeKeywords},
		{"meeting_wake_keywords", in.MeetingWakeKeywords},
	} {
		if err := validateKeywordList(list.field, list.values, 32, 64); err != nil {
			return err
		}
	}
	return nil
}

func validateDeleteBotInput(in *deleteBotToolInput) error {
	return validateRequiredID("bot_id", in.BotID)
}

func validateSetRuleInput(in *setRuleToolInput) error {
	if err := validateRequiredID("bot_id", in.BotID); err != nil {
		return err
	}
	if err := validateRequiredID("rule_id", in.RuleID); err != nil {
		return err
	}
	if err := validateMaxRunes("name", in.Name, 80); err != nil {
		return err
	}
	if err := validateMaxRunes("chat_id", in.ChatID, 100); err != nil {
		return err
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{"chat_name_pattern", in.ChatNamePattern},
		{"chat_desc_pattern", in.ChatDescPattern},
		{"chat_exclude_pattern", in.ChatExcludePattern},
		{"pattern", in.Pattern},
	} {
		if err := validateMaxRunes(field.name, field.value, 256); err != nil {
			return err
		}
	}
	return validateMaxRunes("prompt", in.Prompt, 4000)
}

func validateJoinMeetingInput(in *joinMeetingToolInput) error {
	if err := validateRequiredID("bot_id", in.BotID); err != nil {
		return err
	}
	if err := validateMaxRunes("meeting_no", in.MeetingNo, 32); err != nil {
		return err
	}
	if err := validateMaxRunes("password", in.Password, 32); err != nil {
		return err
	}
	if err := validateMaxRunes("summary_chat_id", in.SummaryChatID, 128); err != nil {
		return err
	}
	return validateMaxRunes("leave_meeting_id", in.LeaveMeetingID, 64)
}

func validateRegisterStartInput(in *registerStartToolInput) error {
	if err := validateRequiredID("bot_id", in.BotID); err != nil {
		return err
	}
	if err := validateOptionalStringPtr("name", in.Name, 80); err != nil {
		return err
	}
	if err := validateOptionalStringPtr("system_prompt", in.SystemPrompt, 16000); err != nil {
		return err
	}
	if err := validateOptionalStringPtr("app_id", in.AppID, 80); err != nil {
		return err
	}
	if in.Domain != nil {
		if region := strings.ToLower(strings.TrimSpace(*in.Domain)); region != "" && region != "feishu" && region != "lark" {
			return invalidToolArg("domain must be feishu or lark")
		}
	}
	return validateKeywordList("meeting_title_keywords", in.MeetingTitleKeywords, 32, 64)
}

func validateRegisterStatusInput(in *registerStatusToolInput) error {
	return validateRequiredID("bot_id", in.BotID)
}

func validateListInput(in *listToolInput) error {
	return validateOptionalID("bot_id", in.BotID)
}

func validateMeetingTranscriptInput(in *meetingTranscriptToolInput) error {
	if err := validateMaxRunes("meeting_id", in.MeetingID, 128); err != nil {
		return err
	}
	return validateOptionalID("bot_id", in.BotID)
}
