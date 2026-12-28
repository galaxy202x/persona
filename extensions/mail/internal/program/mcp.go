package program

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	portable "github.com/nwverse/persona-extensions/extensions/mail/internal/mail"
	"github.com/nwverse/persona-extensions/extensions/mail/internal/program/internal/i18n"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed tools.json
var toolsJSON []byte

func (*Service) Tools() []wire.ConnectorTool {
	var tools []wire.ConnectorTool
	if err := json.Unmarshal(toolsJSON, &tools); err != nil {
		panic(err)
	}
	return tools
}

// toolResult keeps the text response and its success flag together across stdio.
type toolResult struct {
	Content []struct{ Text string }
	IsError bool
}

func textResult(text string, failed bool) toolResult {
	return toolResult{[]struct{ Text string }{{text}}, failed}
}

// Call dispatches one MCP tool invocation. approve is called before sending a
// mail and must return false if the user declined.
func (s *Service) Call(ctx context.Context, name string, args json.RawMessage, approve func(ctx context.Context, summary string, input json.RawMessage) bool) toolResult {
	switch name {
	case ToolAccounts:
		if len(bytes.TrimSpace(args)) > 0 {
			var req struct{}
			if err := portable.DecodeStrictJSON(args, &req, true); err != nil {
				return textResult("invalid arguments: "+err.Error(), true)
			}
		}
		accounts, err := s.ListAccounts()
		if err != nil {
			return textResult(err.Error(), true)
		}
		if len(accounts) == 0 {
			return textResult(noAccounts, true)
		}
		var b strings.Builder
		for _, a := range accounts {
			fmt.Fprintf(&b, "- %s (%s), provider %s, address %s\n", a.Name, a.ID, a.Provider, a.Email)
		}
		return textResult(strings.TrimSpace(b.String()), false)

	case ToolMailboxes:
		var req struct {
			AccountID string `json:"account_id"`
		}
		if err := portable.DecodeStrictJSON(args, &req, true); err != nil || strings.TrimSpace(req.AccountID) == "" {
			return textResult("account_id is required", true)
		}
		boxes, err := s.Mailboxes(ctx, req.AccountID)
		if err != nil {
			return textResult(toolError(ctx, err), true)
		}
		if len(boxes) == 0 {
			return textResult("No selectable mailboxes.", false)
		}
		var b strings.Builder
		for _, box := range boxes {
			fmt.Fprintf(&b, "- mailbox=%q role=%q unseen=%d total=%d\n", box.Name, box.Role, box.Unseen, box.Total)
		}
		return textResult(b.String(), false)

	case ToolSearch:
		res, err := s.search(ctx, args)
		if err != nil {
			return textResult(toolError(ctx, err), true)
		}
		var b strings.Builder
		switch {
		case len(res.Messages) > 0:
			for _, m := range res.Messages {
				fmt.Fprintf(&b, "- uid=%d account=%s mailbox=%s date=%s from=%s <%s> subject=%q\n  %s\n",
					m.UID, m.AccountID, m.Mailbox, m.Date, m.From.Name, m.From.Email, m.Subject, m.Snippet)
			}
			switch {
			case res.HasMore && res.NextBeforeUID > 0:
				fmt.Fprintf(&b, "(more results available; pass before_uid=%d to continue)\n", res.NextBeforeUID)
			case res.HasMore:
				// Every account's inbox at once: a UID only means something in its own account, so there is no
				// before_uid that continues them all.
				b.WriteString("(more results available; search one account with account_id to page further back)\n")
			}
		case res.HasMore && res.NextBeforeUID > 0:
			fmt.Fprintf(&b, "No messages matched among the ones looked at; the headers of older messages were not "+
				"matched yet (pass before_uid=%d to continue).\n", res.NextBeforeUID)
		case res.HasMore:
			b.WriteString("No messages matched among the ones looked at; the headers of older messages were not " +
				"matched yet (search one account with account_id to continue).\n")
		default:
			b.WriteString("No messages matched.\n")
		}
		if res.UIDValidity != 0 {
			fmt.Fprintf(&b, "uid_validity=%d\n", res.UIDValidity)
		}
		if res.HeadersOnly {
			b.WriteString("(For at least one mailbox, subjects, senders and recipients were matched here. This does not look into message bodies.)\n")
		}
		return textResult(b.String(), false)

	case ToolRead:
		var req struct {
			AccountID   string `json:"account_id"`
			UID         uint32 `json:"uid"`
			Mailbox     string `json:"mailbox"`
			UIDValidity uint32 `json:"uid_validity"`
			Part        string `json:"part"`
			Offset      int    `json:"offset"`
		}
		if err := portable.DecodeStrictJSON(args, &req, true); err != nil {
			return textResult("invalid arguments: "+err.Error(), true)
		}
		if req.UID == 0 || strings.TrimSpace(req.AccountID) == "" {
			return textResult("account_id and a positive uid are required", true)
		}
		if req.Part != "" && req.Part != "text" && req.Part != "html" {
			return textResult("part must be text or html", true)
		}
		msg, err := s.GetMessageWithValidity(ctx, req.AccountID, req.UID, req.Mailbox, req.UIDValidity)
		if err != nil {
			return textResult(toolError(ctx, err), true)
		}
		return readMessage(msg, req.Part, req.Offset)

	case ToolSaveAttachment:
		// Only a caller with no node of its own gets here (the node on the agent's machine answers it otherwise).
		return textResult(ToolSaveAttachment+" saves files on the computer the agent runs on and is not available here.", true)

	case ToolMove:
		return s.callMove(ctx, args, approve)
	case ToolSend:
		res, _ := s.callSend(ctx, args, approve)
		return res
	}
	return textResult("unknown tool "+name, true)
}

// toolError is a failed search's or read's answer: the errors that say what happened in words (an incomplete
// search of every account, an account that could not be reached) in the caller's language, any other as it is.
func toolError(ctx context.Context, err error) string {
	var incomplete *IncompleteSearchError
	if errors.As(err, &incomplete) {
		return i18n.Localize(incomplete, i18n.From(ctx))
	}
	var unreachable *UnreachableError
	if errors.As(err, &unreachable) {
		return i18n.Localize(unreachable, i18n.From(ctx))
	}
	var tooLarge *MessageTooLargeError
	if errors.As(err, &tooLarge) {
		return i18n.Localize(localizedMessageTooLarge{tooLarge}, i18n.From(ctx))
	}
	if errors.Is(err, ErrMessageTooLarge) {
		return i18n.Localize(localizedMessageTooLarge{&MessageTooLargeError{Limit: portable.MaxMessageBytes}}, i18n.From(ctx))
	}
	if errors.Is(err, ErrAttachmentTooLarge) {
		return i18n.Localize(localizedAttachmentTooLarge{err}, i18n.From(ctx))
	}
	var validity *UIDValidityError
	if errors.As(err, &validity) {
		return validity.Code() + ": " + validity.Error()
	}
	return err.Error()
}

// noAccounts is mail_accounts' answer without an account.
const noAccounts = "No mail accounts are configured. Ask the user to add one in the Persona app."

// search runs mail_search: its arguments, at most 20 messages unless they say otherwise.
func (s *Service) search(ctx context.Context, args json.RawMessage) (*ListResult, error) {
	var req struct {
		AccountID string `json:"account_id"`
		Mailbox   string `json:"mailbox"`
		Query     string `json:"query"`
		Limit     int    `json:"limit"`
		BeforeUID uint32 `json:"before_uid"`
	}
	if err := portable.DecodeStrictJSON(args, &req, true); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if req.Limit == 0 {
		req.Limit = 20
	}
	return s.ListMessages(ctx, ListOptions{
		AccountID: MailAccountID(req.AccountID), Mailbox: req.Mailbox, Query: req.Query, Limit: req.Limit, BeforeUID: req.BeforeUID,
	})
}

// CallRef is Call that also says the Message-ID of the mail mail_send handed to the transport (SendMessage, without the
// angle brackets): empty for any other tool, and when nothing was sent.
func (s *Service) CallRef(ctx context.Context, name string, args json.RawMessage, approve func(ctx context.Context, summary string, input json.RawMessage) bool) (toolResult, string) {
	if name == ToolSend {
		return s.callSend(ctx, args, approve)
	}
	return s.Call(ctx, name, args, approve), ""
}

// callSend is mail_send.
func (s *Service) callSend(ctx context.Context, args json.RawMessage, approve func(ctx context.Context, summary string, input json.RawMessage) bool) (toolResult, string) {
	if approve == nil {
		return textResult(i18n.T(i18n.From(ctx), "mail-errors.send_approval_required"), true), ""
	}
	return s.sendTool(ctx, args, approve, approve)
}

func formatAddresses(addrs []Address) string { return portable.FormatAddresses(addrs) }

func wrapIDs(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "<" + id + ">"
	}
	return out
}
