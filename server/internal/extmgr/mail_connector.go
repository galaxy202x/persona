package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// mailConnector is mail as a connector (docs/plans/plan-connectors.md "3. Migration"): so far what goes into the knowledge
// base, by one cursor per mailbox (the newest UID archived, see Changes), its inbox, its tools and mail_send through the gate;
// Settings › Connectors draws its row from the connectors list (?all=1, migration M3–M6).
type mailConnector struct{ h *Manager }

// kbMailPoll is how often the knowledge base asks mail for changes (its manifest's Poll).
const kbMailPoll = 6 * time.Minute

func (mailConnector) ID() string   { return "mail" }
func (mailConnector) Name() string { return "邮件" }

// Manifest: the coding agents get mail too; IMAP is slow and Gmail goes through a proxy, so it is asked for changes
// less often. Its inbox is the mail rounds' (readMail), with the Add to Inbox switch (#5307).
func (mailConnector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities:  []connector.Capability{connector.CapTools, connector.CapActions, connector.CapArchive},
		AgentTools:    []string{"mail_*"},
		ConfirmAlways: []string{mailwire.ToolMove},
		VisibleWrites: []connector.VisibleWritePolicy{
			{
				Action:            mailwire.ToolSend,
				Audience:          connector.VisibleWriteAudienceHumanExternal,
				Format:            connector.VisibleWriteFormatPlain,
				VisibleTextFields: []string{"subject", "text", "html"},
			},
			{
				Action:   mailwire.ToolMove,
				Audience: connector.VisibleWriteAudienceOwnerInternal,
			},
		},
		Poll:        kbMailPoll,
		InboxSwitch: true,
	}
}

// Limit full-text reads across the entire poll. Other messages use their snippet.
const mailArchiveReads = 10

// Changes is mail newer than the last UID archived per mailbox, oldest first, one chat per account and
// correspondent (mail-<account>-<address>); subject + text, 4 000 characters. An account that cannot be read is
// skipped this time. A partial read returns safe progress along with a short error code.
func (c mailConnector) Changes(ctx context.Context, cursor string, _ int) ([]connector.ChatBatch, string, bool, error) {
	round := c.h.startMailSync(kbMailPoll)
	defer func() { c.h.saveMailSync(ctx, round) }()
	accounts, err := c.h.mail.ListAccounts()
	inventoryCode := confirmedMailReadError(err)
	round.note(connectorwire.SyncArchiveAccounts, "", inventoryCode)
	if err != nil {
		return nil, cursor, false, mailArchiveReadError(inventoryCode)
	}
	round.listed(accounts)
	archive := c.h.mail.OpenArchive(cursor)
	var batches []connector.ChatBatch
	var readErr mailArchiveReadError
	more := false
	for _, a := range accounts {
		boxes, err := c.h.mail.IntakeMailboxes(ctx, a.ID.String())
		folderCode := confirmedMailReadError(err)
		round.note(connectorwire.SyncArchiveFolders, a.ID, folderCode)
		if err != nil {
			readErr = readErr.with(folderCode)
			boxes = []string{"INBOX"} // Keep collecting INBOX while folder discovery is unavailable.
		}
		var summaries, gaps mailArchiveReadError
		completeGap := true
		for _, box := range boxes {
			page, err := archive.ReadFolder(ctx, a.ID, box)
			if err != nil {
				return nil, cursor, false, err
			}
			first, gap := confirmedMailReadError(page.FirstErr), confirmedMailReadError(page.GapErr)
			summaries, gaps = summaries.with(first), gaps.with(gap)
			readErr = readErr.with(first).with(gap)
			completeGap = completeGap && first == "" && !page.More
			for _, m := range page.Messages {
				batches = append(batches, archiveMessage(ctx, archive, a, box, m.Summary, m.Receipt, len(batches) < mailArchiveReads, &round))
			}
			more = more || page.More
		}
		if summaries != "" || folderCode == "" && len(boxes) > 0 {
			round.note(connectorwire.SyncArchiveSummaries, a.ID, connectorwire.SyncReadCode(summaries))
		}
		if gaps != "" || folderCode == "" && completeGap {
			round.note(connectorwire.SyncArchiveGap, a.ID, connectorwire.SyncReadCode(gaps))
		}
		accountCode := mailArchiveReadError(folderCode).with(connectorwire.SyncReadCode(summaries)).with(connectorwire.SyncReadCode(gaps))
		if accountCode != "" || completeGap {
			round.note(connectorwire.SyncArchiveAccount, a.ID, connectorwire.SyncReadCode(accountCode))
		}
		readErr = readErr.with(round.code(connectorwire.SyncArchiveAccount, a.ID))
	}
	next := archive.Cursor(readErr == "")
	if readErr != "" {
		return batches, next, more, readErr
	}
	return batches, next, more, nil
}

type mailArchiveReadError connectorwire.SyncReadCode

func (e mailArchiveReadError) Error() string { return "mail archive read: " + string(e) }

func (e mailArchiveReadError) with(code connectorwire.SyncReadCode) mailArchiveReadError {
	if e == "" || code == connectorwire.SyncReadLoginRefused {
		return mailArchiveReadError(code)
	}
	return e
}

func archiveMessage(ctx context.Context, archive mailwire.Archive, a mailwire.MailAccount, box string, m mailwire.MailSummary, id string, readFull bool, round *mailSyncRound) connector.ChatBatch {
	text := m.Snippet
	if readFull && round.code(connectorwire.SyncArchiveAccount, a.ID) != connectorwire.SyncReadLoginRefused {
		full, err := archive.GetMessage(ctx, a.ID.String(), m.UID, box)
		if full != nil && strings.TrimSpace(full.Text) != "" {
			text = full.Text
		}
		round.noteBody(connectorwire.SyncArchiveBody, connectorwire.SyncArchiveAccount, a.ID, full, err)
	}
	at, _ := time.Parse(time.RFC3339, m.Date)
	addr, name := strings.ToLower(m.From.Email), m.From.Name
	if name == "" {
		name = addr
	}
	return connector.ChatBatch{
		Chat: kb.SourceChat{ID: a.ID.String() + "-" + addr, Name: name + " · 邮件", Kind: "mail"},
		Messages: []kb.SourceMessage{{ID: id, SenderID: addr, SenderName: name, At: at, Type: "TEXT",
			SenderHandles: []kb.Handle{{Kind: kb.HandleEmail, Value: addr}},
			Mine:          strings.EqualFold(addr, a.Email),
			Text:          "【" + m.Subject + "】" + clip(strings.TrimSpace(text), 4000)}},
	}
}

func isMailAction(name string) bool { return name == mailwire.ToolSend || name == mailwire.ToolMove }

// Tools are mail's read tools. Writes go through the connector gate.
func (c mailConnector) Tools() []proto.Tool {
	var out []proto.Tool
	for _, t := range c.h.mail.Tools() {
		if !isMailAction(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

func (c mailConnector) Actions() []proto.Tool {
	var out []proto.Tool
	for _, t := range c.h.mail.Tools() {
		if isMailAction(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

func (c mailConnector) Call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	return toolText(c.h.mail.Call(ctx, name, args, nil))
}

var _ connector.ReadJSON = mailConnector{}

// CallJSON is connector.ReadJSON: mail_accounts and mail_search as JSON for subscriptions (mailwire.Service.CallJSON),
// mail_read as its text.
func (c mailConnector) CallJSON(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, bool, error) {
	return c.h.mail.CallJSON(ctx, name, args)
}

// mailMoveCall carries the prepared move from Describe to DoRef within this connector call. The registry invokes
// them synchronously around the confirmation step. Ungated paths never acquire a prepared move.
type mailMoveCall struct {
	apply   mailwire.PreparedMove
	summary string
}
type mailMoveKey struct{}

// Describe refuses an invalid write before the user is asked.
func (c mailConnector) Describe(ctx context.Context, name string, args json.RawMessage) (connector.Action, string, error) {
	act := connector.Action{Name: name}
	if name == mailwire.ToolMove {
		call, _ := ctx.Value(mailMoveKey{}).(*mailMoveCall)
		if call == nil {
			return act, "", mailMoveNeedsApproval(ctx)
		}
		summary, move, err := c.h.mail.PrepareMove(ctx, args)
		if err != nil {
			return act, "", mailMoveError(ctx, err)
		}
		call.apply = move
		call.summary = summary
		return act, summary, nil
	}
	summary, err := c.h.mail.SendSummary(args)
	return act, summary, err
}

func mailMoveNeedsApproval(ctx context.Context) error {
	return errors.New(i18n.T(i18n.From(ctx), "mail-errors.move_approval_required"))
}

func mailMoveError(ctx context.Context, err error) error {
	text := i18n.Localize(err, i18n.From(ctx))
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		return fmt.Errorf("%s: %s", coded.Code(), text)
	}
	return errors.New(text)
}

// Do sends it (the gate let it through).
func (c mailConnector) Do(ctx context.Context, name string, args json.RawMessage) (string, error) {
	done, err := c.DoRef(ctx, name, args)
	return done.Text, err
}

var _ connector.RefActions = mailConnector{}

// A send with files must go through both owner decisions. Old providers
// cannot silently discard references or send files under a plain send grant.
type mailAttachmentSender interface {
	CallApprovedSend(context.Context, json.RawMessage, func(context.Context, string, json.RawMessage) bool) (proto.ToolResult, string)
}

func mailHasAttachments(name string, args json.RawMessage) bool {
	if name != mailwire.ToolSend {
		return false
	}
	var req struct {
		Attachments []json.RawMessage `json:"attachments"`
	}
	return json.Unmarshal(args, &req) == nil && len(req.Attachments) > 0
}

// DoRef is Do with the Message-ID written into the header of the mail handed to the transport, without the angle
// brackets (connector.RefActions); whether a provider keeps it as written has not been verified.
func (c mailConnector) DoRef(ctx context.Context, name string, args json.RawMessage) (connector.DoResult, error) {
	if name == mailwire.ToolMove {
		call, _ := ctx.Value(mailMoveKey{}).(*mailMoveCall)
		if call == nil || call.apply == nil || ctx.Err() != nil {
			return connector.DoResult{}, mailMoveNeedsApproval(ctx)
		}
		apply := call.apply
		call.apply = nil
		result, err := apply(ctx)
		if err != nil {
			return connector.DoResult{}, mailMoveError(ctx, err)
		}
		raw, err := json.Marshal(result)
		if err != nil {
			return connector.DoResult{}, mailMoveError(ctx, err)
		}
		return connector.DoResult{Text: string(raw)}, nil
	}
	var res proto.ToolResult
	var messageID string
	sender, ok := c.h.mail.(mailAttachmentSender)
	if mailHasAttachments(name, args) {
		trace, _ := ctx.Value(sentTraceKey{}).(*sentTrace)
		if !ok || trace == nil || trace.card == "" || trace.answeredBy != "" || !connector.ConfirmsEach(ctx) {
			return connector.DoResult{}, errors.New(i18n.T(i18n.From(ctx), "mail-errors.attachments_declined"))
		}
		res, messageID = sender.CallApprovedSend(ctx, args, func(ctx context.Context, summary string, input json.RawMessage) bool {
			answer, _ := c.h.approveCardWithClass(ctx, trace.by, name, summary, input, proto.DecisionOutward, true)
			return answer.UserAllowed() && !answer.Remembered
		})
	} else if name == mailwire.ToolSend && ok {
		res, messageID = sender.CallApprovedSend(ctx, args, nil)
	} else {
		res, messageID = c.h.mail.CallRef(ctx, name, args, nil)
	}
	text, err := toolText(res)
	return connector.DoResult{Text: text, MessageRef: messageID}, err
}

// errMailAttachmentUnavailable: mail_save_attachment is not offered to the caller (mail is off, not set up, or not
// given to it), so neither are the bytes.
var errMailAttachmentUnavailable = errors.New("mail is not available")

// MailAttachment answers a node's mail.attachment (proto.MethodMailAttachment) for mail_save_attachment: one
// attachment's bytes, at most proto.MaxMailAttachment, only while the mail connector offers the tool to that caller
// (assistant: an assistant conversation, which the assistant has checked; an agent gets it only when mail's tools go to
// the agents too). The machine and conversation checks of mcp.call are the assistant's (fleet_tools.go mailAttachment).
func (h *Manager) MailAttachment(ctx context.Context, req proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	if !h.ready(ctx) || h.mail == nil || h.connectors == nil || !h.offersTool(ctx, mailwire.ToolSaveAttachment, req.Assistant) {
		return proto.MailAttachment{}, errMailAttachmentUnavailable
	}
	a, data, err := h.mail.FetchAttachment(ctx, req.AccountID, req.UID, req.Mailbox, req.AttachmentID, proto.MaxMailAttachment)
	if err != nil {
		return proto.MailAttachment{}, err
	}
	return proto.MailAttachment{Filename: a.Filename, Mime: a.Mime, Size: a.Size, Data: data}, nil
}

// offersTool says whether a connector that is ok lists the tool name for this caller: the agents' tools to everyone,
// the assistant-only ones to an assistant conversation (what AgentTools hands out).
func (h *Manager) offersTool(ctx context.Context, name string, assistant bool) bool {
	is := func(t proto.Tool) bool { return t.Name == name }
	return slices.ContainsFunc(h.connectors.ToolsFor(ctx, true), is) ||
		assistant && slices.ContainsFunc(h.connectors.ToolsFor(ctx, false), is)
}

// toolText is a tool result as text, its error as an error (connector.ReadTools / Actions return them that way).
func toolText(r proto.ToolResult) (string, error) {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	if r.IsError {
		return "", errors.New(b.String())
	}
	return b.String(), nil
}
