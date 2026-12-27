package cardanswer

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// errInOrca refuses an answer to a card only Orca takes the answer to (proto.AnswerAppOrca).
var errInOrca = i18n.Err("card-answer_in.orca")

// ReadOnly is why ix, a card to read (proto.Interaction.TerminalOnly), takes no answer: where to give it instead.
func ReadOnly(ix proto.Interaction) error {
	switch {
	case ix.AnswerIn == proto.AnswerAppOrca:
		return errInOrca
	case ix.Kind == proto.IxScreen:
		return codexq.ErrTerminalReview
	}
	return codexq.ErrTerminalOnly
}

// HandsBack reports whether r only puts away ix, a terminal's dialog that is answered in the terminal alone: whoever has
// the card leaves the dialog to the computer. No key is pressed, and the same dialog is not asked again (screencard.HandedBack).
// A dismissal that names a choice as well is an answer, and refused as one. The assistant may not hand it back: the owner
// would not hear of a dialog that still holds their Agent.
func HandsBack(ix proto.Interaction, r proto.Resolution) bool {
	r.Reason, r.ReceiptMessage, r.ModeActor, r.AttachReceipt = "", "", nil, false // about the answer, no part of it
	alone, err := json.Marshal(r)
	return ix.Kind == proto.IxScreen && ix.AnswerIn == "" && err == nil && string(alone) == `{"dismiss":true}`
}

// IsReadOnly reports whether err is ReadOnly's: the route answers it with the code terminal_only.
func IsReadOnly(err error) bool {
	return errors.Is(err, errInOrca) || errors.Is(err, codexq.ErrTerminalReview) || errors.Is(err, codexq.ErrTerminalOnly)
}
