package models

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// KeepJudgeError is what is kept of why a judgment could not be made: the words, clipped (a model service's error can be
// a page), whether its provider was away (OutageCaused), and the pause of its connection that kept the judge from being
// asked. JudgeError makes the error of it again.
func KeepJudgeError(err error) (text string, outage *bool, paused *ai.Pause) {
	away := OutageCaused(err)
	var held *ai.PausedError
	if errors.As(err, &held) {
		paused = &held.Pause
	}
	return textfmt.Clip(textfmt.OneLine(err.Error()), 300), &away, paused
}

// JudgeError is the error that KeepJudgeError kept, nil without words: it is still each of kinds whose words it has, a
// pause until the same time, and an outage's or not. outage nil: an older manager kept it, and its words tell.
func JudgeError(text string, outage *bool, paused *ai.Pause, kinds ...error) error {
	if text == "" {
		return nil
	}
	e := keptJudgeError{text: text, outage: outage}
	for _, kind := range kinds {
		if strings.Contains(text, kind.Error()) {
			e.kinds = append(e.kinds, kind)
		}
	}
	if paused != nil {
		e.kinds = append(e.kinds, &ai.PausedError{Pause: *paused})
	}
	return e
}

type keptJudgeError struct {
	text   string
	outage *bool
	kinds  []error
}

func (e keptJudgeError) Error() string   { return e.text }
func (e keptJudgeError) Unwrap() []error { return e.kinds }

// OutageCaused reports whether err, a judgment's, comes from its provider being away: held, or not answering.
func OutageCaused(err error) bool {
	var kept keptJudgeError
	if errors.As(err, &kept) && kept.outage != nil {
		return *kept.outage
	}
	if ai.IsNotConfigured(err) || ai.IsModelUnavailable(err) || ai.IsContextTooLong(err) {
		return false
	}
	return ai.IsPaused(err) || ai.Transient(err) || OutageCausedText(err.Error())
}

// OutageCausedText reports whether an error text describes an upstream/provider availability failure
// rather than an unrelated client, auth, configuration, routing, or context error.
func OutageCausedText(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" || proto.UnrecoverableTurnErrorCode(text) != "" {
		return false
	}
	code := TurnErrorCode(text)
	if UserTurnError(code) || code == proto.TurnErrorToolSearchUnsupported {
		return false
	}
	if code == proto.TurnErrorUpstreamUnavailable || code == proto.TurnErrorCapacityUnavailable {
		return true
	}
	if modelretry.AccountExhausted(text) || modelretry.UpstreamServerError(text) {
		return true
	}
	return RateLimitTurnText(text)
}
