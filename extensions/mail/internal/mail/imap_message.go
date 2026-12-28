package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	gomessage "github.com/emersion/go-message"
	gomail "github.com/emersion/go-message/mail"
)

// MaxMessageBytes caps the raw RFC 822 size GetMessage will buffer into memory.
// It fits a maximum-sized attachment (25 MiB decoded, ~34.2 MiB base64) plus
// headers and body while preventing unbounded allocations from oversized mail.
const MaxMessageBytes = 50 << 20

// ErrMessageTooLarge reports a message rejected for exceeding the size cap.
var ErrMessageTooLarge = errors.New("message too large")

// ErrUIDValidityChanged reports that a mailbox's UIDVALIDITY no longer matches
// the caller-supplied generation, so cached UIDs may refer to different mail.
var ErrUIDValidityChanged = errors.New("mail: mailbox was renumbered")

// ErrUnexpectedFetchResponse reports an IMAP metadata probe that returned
// unexpected literal data exceeding the probe safety bound.
var ErrUnexpectedFetchResponse = errors.New("mail: unexpected literal in message size probe")

// UIDValidityError describes an operation refused because the selected
// mailbox's UIDVALIDITY did not match the caller's expected value.
type UIDValidityError struct {
	Mailbox  string
	Expected uint32
	Actual   uint32
}

func (e *UIDValidityError) Error() string {
	if e.Expected != 0 || e.Actual != 0 {
		return fmt.Sprintf("%s (expected uid_validity %d, got %d)", ErrUIDValidityChanged, e.Expected, e.Actual)
	}
	return ErrUIDValidityChanged.Error()
}

func (e *UIDValidityError) Unwrap() error { return ErrUIDValidityChanged }

func (*UIDValidityError) Code() string { return "mail_uid_validity_changed" }

func (*UIDValidityError) HTTPStatus() int { return http.StatusConflict }

// MessageTooLargeError describes a message rejected for exceeding a byte limit.
type MessageTooLargeError struct {
	Size  int64 // reported or observed byte size; 0 when unknown
	Limit int64
}

func (e *MessageTooLargeError) Error() string {
	if e.Size > 0 {
		return fmt.Sprintf("%s: %d bytes, the limit is %d", ErrMessageTooLarge, e.Size, e.Limit)
	}
	return fmt.Sprintf("%s: exceeds limit of %d bytes", ErrMessageTooLarge, e.Limit)
}

func (e *MessageTooLargeError) Unwrap() error { return ErrMessageTooLarge }

func (*MessageTooLargeError) Code() string { return "mail_message_too_large" }

func (*MessageTooLargeError) HTTPStatus() int { return http.StatusRequestEntityTooLarge }

func (s *IMAP) maxMessageBytes() int64 {
	if s.limits.MaxMessageBytes > 0 {
		return s.limits.MaxMessageBytes
	}
	return MaxMessageBytes
}

// drainLiteralUntilErr reads and discards lit in small chunks so go-imap's
// reader unblocks from <-done. It yields before each read so a concurrent
// c.Close() closes the underlying socket promptly. It returns true when lit
// ended before reaching its declared size (either a non-EOF error or an early
// io.EOF from a peer disconnect), meaning io.LimitedReader still has N > 0 and
// callers must wait for c.Close() directly without calling msg.Next()/fetch.Close().
func drainLiteralUntilErr(lit io.Reader, alreadyRead int64) bool {
	if lit == nil {
		return false
	}
	lr, hasSize := lit.(imap.LiteralReader)
	consumed := alreadyRead
	var scratch [4096]byte
	for {
		runtime.Gosched()
		n, err := lit.Read(scratch[:])
		consumed += int64(n)
		if err != nil {
			if err != io.EOF {
				return true
			}
			return hasSize && consumed < lr.Size()
		}
	}
}

// abortFetch evicts and closes c while unblocking go-imap's reader from any
// open literal so the connection is discarded promptly without deadlocking or
// reading an unbounded stream. When a literal ends prematurely (non-EOF error
// or early EOF with remaining LimitedReader bytes), it waits for c.Close()
// directly without calling fetch.Close(), avoiding concurrent bufio.Reader
// access from FetchMessageData.discard().
func (s *IMAP) abortFetch(accountID string, c *imapclient.Client, fetch *imapclient.FetchCommand, msg *imapclient.FetchMessageData, activeLit io.Reader, activeConsumed int64) {
	s.host.UpdateSession(accountID, func(entry *Session) {
		if entry.client == c {
			*entry = Session{}
		}
	})
	started := make(chan struct{})
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		close(started)
		_ = c.Close()
	}()
	<-started
	runtime.Gosched()
	if drainLiteralUntilErr(activeLit, activeConsumed) {
		<-closed
		<-c.Closed()
		return
	}
	if msg == nil && fetch != nil {
		msg = fetch.Next()
	}
	for ; msg != nil; msg = fetch.Next() {
		for item := msg.Next(); item != nil; item = msg.Next() {
			var lit io.Reader
			switch item := item.(type) {
			case imapclient.FetchItemDataBodySection:
				lit = item.Literal
			case imapclient.FetchItemDataBinarySection:
				lit = item.Literal
			}
			if drainLiteralUntilErr(lit, 0) {
				<-closed
				<-c.Closed()
				return
			}
		}
	}
	<-closed
	<-c.Closed()
}

// readBoundedLiteral reads up to limit bytes from lit in fixed chunks without
// pre-allocating based on an untrusted literal size. It returns consumed bytes,
// exceeded=true when the literal declares or streams more than limit bytes, or
// err!=nil on a transport error or truncated literal (early EOF before Size()).
func readBoundedLiteral(lit io.Reader, limit int64) ([]byte, int64, bool, error) {
	if limit < 0 {
		return nil, 0, true, nil
	}
	lr, hasSize := lit.(imap.LiteralReader)
	if hasSize && lr.Size() > limit {
		return nil, 0, true, nil
	}
	var out bytes.Buffer
	var consumed int64
	buf := make([]byte, 32<<10)
	for {
		want := int64(len(buf))
		left := limit - consumed + 1
		if want > left {
			want = left
		}
		n, err := lit.Read(buf[:int(want)])
		if n > 0 {
			consumed += int64(n)
			if consumed > limit {
				return nil, consumed, true, nil
			}
			out.Write(buf[:n])
		}
		if err == io.EOF {
			if hasSize && consumed < lr.Size() {
				return nil, consumed, false, io.ErrUnexpectedEOF
			}
			return out.Bytes(), consumed, false, nil
		}
		if err != nil {
			return nil, consumed, false, err
		}
	}
}

// readCappedAndDrainLiteral retains up to keepLimit bytes and drains at most
// drainLimit total bytes from lit. It returns exceeded=true if the literal
// declares or streams more than drainLimit bytes, or err!=nil on a transport
// error or truncated literal (early EOF before Size()).
func readCappedAndDrainLiteral(lit io.Reader, keepLimit, drainLimit int64) ([]byte, int64, bool, error) {
	if drainLimit < 0 {
		return nil, 0, true, nil
	}
	if keepLimit < 0 {
		keepLimit = 0
	}
	if keepLimit > drainLimit {
		keepLimit = drainLimit
	}
	lr, hasSize := lit.(imap.LiteralReader)
	if hasSize && lr.Size() > drainLimit {
		return nil, 0, true, nil
	}
	var out bytes.Buffer
	var consumed int64
	var buf [4096]byte
	for {
		want := int64(len(buf))
		left := drainLimit - consumed + 1
		if want > left {
			want = left
		}
		n, err := lit.Read(buf[:int(want)])
		if n > 0 {
			consumed += int64(n)
			if consumed > drainLimit {
				return nil, consumed, true, nil
			}
			if keepLeft := keepLimit - int64(out.Len()); keepLeft > 0 {
				take := min(int64(n), keepLeft)
				out.Write(buf[:int(take)])
			}
		}
		if err == io.EOF {
			if hasSize && consumed < lr.Size() {
				return nil, consumed, false, io.ErrUnexpectedEOF
			}
			return out.Bytes(), consumed, false, nil
		}
		if err != nil {
			return nil, consumed, false, err
		}
	}
}

// GetMessage fetches one full message. It never marks the message as seen.
func (s *IMAP) GetMessage(ctx context.Context, accountID string, uid uint32, mailbox string, validity uint32) (*MailMessage, error) {
	if uid == 0 {
		return nil, errors.New("invalid uid")
	}
	a, err := s.host.Account(accountID)
	if err != nil {
		return nil, err
	}
	if mailbox == "" {
		mailbox = "INBOX"
	}
	maxBytes := s.maxMessageBytes()
	var out *MailMessage
	err = s.withConn(ctx, a, "read "+mailbox, func(c *imapclient.Client) error {
		out = nil
		sel, err := c.Select(mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			return FailedAt("select "+mailbox, err)
		}
		if validity != 0 && sel.UIDValidity != validity {
			return FailedAt("select "+mailbox, &UIDValidityError{Mailbox: mailbox, Expected: validity, Actual: sel.UIDValidity})
		}

		// Phase 1: check existence and RFC822.SIZE before requesting BODY.PEEK[]
		// so honest servers never transmit an oversized body and the cached
		// session stays clean for subsequent operations.
		reportedSize, found, err := s.fetchMessageSize(a.ID.String(), c, imap.UID(uid), maxBytes)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("message %d not found in %s", uid, mailbox)
		}
		if reportedSize > maxBytes {
			return &MessageTooLargeError{Size: reportedSize, Limit: maxBytes}
		}

		// Phase 2: stream the full message with a hard byte bound in case the
		// server omitted or under-reported RFC822.SIZE.
		matched, err := s.fetchMessageBounded(a.ID.String(), c, imap.UID(uid), maxBytes)
		if err != nil {
			return err
		}
		if matched == nil {
			return fmt.Errorf("message %d not found in %s", uid, mailbox)
		}
		out = MessageFrom(a, mailbox, matched)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// fetchMessageSize runs a lightweight metadata FETCH (UID + RFC822.SIZE) and
// defends against unexpected large literals from adversarial servers.
func (s *IMAP) fetchMessageSize(accountID string, c *imapclient.Client, uid imap.UID, maxBytes int64) (int64, bool, error) {
	const maxUnexpectedLiteral = 4 << 10
	fetch := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{
		UID:        true,
		RFC822Size: true,
	})
	var (
		found          bool
		reportedSize   int64
		unexpectedLeft = int64(maxUnexpectedLiteral)
	)
	drainUnexpected := func(msg *imapclient.FetchMessageData, lit imap.LiteralReader, gotUID imap.UID, size int64) error {
		if lit == nil {
			return nil
		}
		_, consumed, exceeded, rerr := readCappedAndDrainLiteral(lit, 0, unexpectedLeft)
		if rerr != nil {
			<-c.Closed()
			return FailedAt("fetch", rerr)
		}
		if exceeded {
			s.abortFetch(accountID, c, fetch, msg, lit, consumed)
			if gotUID == uid && size > maxBytes {
				return &MessageTooLargeError{Size: size, Limit: maxBytes}
			}
			if found && reportedSize > maxBytes {
				return &MessageTooLargeError{Size: reportedSize, Limit: maxBytes}
			}
			return FailedAt("fetch", ErrUnexpectedFetchResponse)
		}
		unexpectedLeft -= consumed
		return nil
	}
	for msg := fetch.Next(); msg != nil; msg = fetch.Next() {
		var (
			gotUID imap.UID
			size   int64
		)
		for item := msg.Next(); item != nil; item = msg.Next() {
			switch item := item.(type) {
			case imapclient.FetchItemDataUID:
				gotUID = item.UID
			case imapclient.FetchItemDataRFC822Size:
				size = item.Size
			case imapclient.FetchItemDataBodySection:
				if err := drainUnexpected(msg, item.Literal, gotUID, size); err != nil {
					return 0, false, err
				}
			case imapclient.FetchItemDataBinarySection:
				if err := drainUnexpected(msg, item.Literal, gotUID, size); err != nil {
					return 0, false, err
				}
			}
		}
		if gotUID == uid {
			found = true
			reportedSize = size
		}
	}
	if err := fetch.Close(); err != nil {
		return 0, false, FailedAt("fetch", err)
	}
	return reportedSize, found, nil
}

// fetchMessageBounded streams one message with FetchCommand.Next() and aborts
// immediately—evicting and closing c—if RFC822.SIZE or streamed literal bytes
// exceed maxBytes.
func (s *IMAP) fetchMessageBounded(accountID string, c *imapclient.Client, uid imap.UID, maxBytes int64) (*imapclient.FetchMessageBuffer, error) {
	fetch := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{
		UID:          true,
		Envelope:     true,
		Flags:        true,
		InternalDate: true,
		RFC822Size:   true,
		BodySection:  []*imap.FetchItemBodySection{{Peek: true}},
	})
	remaining := maxBytes
	var matched *imapclient.FetchMessageBuffer
	for msg := fetch.Next(); msg != nil; msg = fetch.Next() {
		buf := &imapclient.FetchMessageBuffer{SeqNum: msg.SeqNum}
		for item := msg.Next(); item != nil; item = msg.Next() {
			switch item := item.(type) {
			case imapclient.FetchItemDataUID:
				buf.UID = item.UID
			case imapclient.FetchItemDataFlags:
				buf.Flags = item.Flags
			case imapclient.FetchItemDataEnvelope:
				buf.Envelope = item.Envelope
			case imapclient.FetchItemDataInternalDate:
				buf.InternalDate = item.Time
			case imapclient.FetchItemDataRFC822Size:
				buf.RFC822Size = item.Size
				if item.Size > maxBytes {
					s.abortFetch(accountID, c, fetch, msg, nil, 0)
					return nil, &MessageTooLargeError{Size: item.Size, Limit: maxBytes}
				}
			case imapclient.FetchItemDataBodySection:
				var data []byte
				if item.Literal != nil {
					var consumed int64
					var exceeded bool
					var rerr error
					data, consumed, exceeded, rerr = readBoundedLiteral(item.Literal, remaining)
					if rerr != nil {
						<-c.Closed()
						return nil, FailedAt("fetch", rerr)
					}
					if exceeded {
						var size int64
						if s := item.Literal.Size(); s > maxBytes {
							size = s
						}
						s.abortFetch(accountID, c, fetch, msg, item.Literal, consumed)
						return nil, &MessageTooLargeError{Size: size, Limit: maxBytes}
					}
					remaining -= int64(len(data))
				}
				buf.BodySection = append(buf.BodySection, imapclient.FetchBodySectionBuffer{
					Section: item.Section,
					Bytes:   data,
				})
			case imapclient.FetchItemDataBinarySection:
				if item.Literal != nil {
					_, consumed, exceeded, rerr := readCappedAndDrainLiteral(item.Literal, 0, remaining)
					if rerr != nil {
						<-c.Closed()
						return nil, FailedAt("fetch", rerr)
					}
					if exceeded {
						var size int64
						if s := item.Literal.Size(); s > maxBytes {
							size = s
						}
						s.abortFetch(accountID, c, fetch, msg, item.Literal, consumed)
						return nil, &MessageTooLargeError{Size: size, Limit: maxBytes}
					}
					remaining -= consumed
				}
			}
		}
		if buf.UID == uid && matched == nil {
			matched = buf
		}
	}
	if err := fetch.Close(); err != nil {
		return nil, FailedAt("fetch", err)
	}
	return matched, nil
}

// SeenFlags says, for each of uids still in mailbox, whether it is seen; a UID the mailbox no longer has (moved,
// archived or deleted) is not in the map. One read-only UID FETCH (FLAGS): nothing is marked.
func (s *IMAP) SeenFlags(ctx context.Context, accountID, mailbox string, uids []uint32) (map[uint32]bool, error) {
	a, err := s.host.Account(accountID)
	if err != nil {
		return nil, err
	}
	if mailbox == "" {
		mailbox = "INBOX"
	}
	out := map[uint32]bool{}
	if len(uids) == 0 {
		return out, nil
	}
	wanted := make(map[uint32]struct{}, len(uids))
	var set imap.UIDSet
	for _, uid := range uids {
		if uid == 0 {
			return nil, errors.New("invalid uid")
		}
		wanted[uid] = struct{}{}
		set.AddNum(imap.UID(uid))
	}
	err = s.withConn(ctx, a, "seen flags "+mailbox, func(c *imapclient.Client) error {
		clear(out)
		if _, err := c.Select(mailbox, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
			return FailedAt("select "+mailbox, err)
		}
		msgs, err := c.Fetch(set, &imap.FetchOptions{UID: true, Flags: true}).Collect()
		if err != nil {
			return FailedAt("fetch", err)
		}
		for _, m := range msgs {
			u := uint32(m.UID)
			if _, ok := wanted[u]; ok {
				out[u] = hasFlag(m.Flags, imap.FlagSeen)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// MessageFrom parses a fully fetched message.
func MessageFrom(a *MailAccount, mailbox string, m *imapclient.FetchMessageBuffer) *MailMessage {
	sum := envelopeSummary(a, mailbox, m)
	msg := &MailMessage{MailSummary: sum, Attachments: []Attachment{}, References: []string{}, Cc: []Address{}}

	var raw []byte
	for _, sec := range m.BodySection {
		if sec.Section != nil && len(sec.Section.Part) == 0 && sec.Section.Specifier == imap.PartSpecifierNone {
			raw = sec.Bytes
		}
	}
	if raw == nil && len(m.BodySection) > 0 {
		raw = m.BodySection[0].Bytes
	}
	ParseMessage(raw, msg)
	msg.OpenURL = MessageOpenURL(a, msg.MessageID)
	msg.HasAttach = len(msg.Attachments) > 0
	msg.Snippet = TruncateRunes(strings.Join(strings.Fields(msg.Text), " "), SnippetRunes)
	if msg.Snippet == "" {
		msg.Snippet = TruncateRunes(strings.Join(strings.Fields(StripHTML(msg.HTML)), " "), SnippetRunes)
	}
	return msg
}

// ParseMessage fills text, html, attachments and threading headers.
func ParseMessage(raw []byte, msg *MailMessage) {
	if len(raw) == 0 {
		return
	}
	// Headers first, so threading info survives a body parse failure.
	if h, err := readMailHeader(raw); err == nil {
		// The envelope's Message-ID comes from the same strict parser, so it is empty for an id without '@'.
		if msg.MessageID == "" {
			if ids := MsgIDs(h, "Message-Id"); len(ids) > 0 {
				msg.MessageID = MailMessageID(ids[0])
			}
		}
		if ids := MsgIDs(h, "In-Reply-To"); len(ids) > 0 {
			msg.InReplyTo = ids[len(ids)-1]
		}
		if ids := MsgIDs(h, "References"); len(ids) > 0 {
			msg.References = ids
		}
		if len(msg.To) == 0 {
			if addrs, err := h.AddressList("To"); err == nil {
				for _, a := range addrs {
					msg.To = append(msg.To, Address{Name: a.Name, Email: a.Address})
				}
			}
		}
		if addrs, err := h.AddressList("Cc"); err == nil {
			for _, a := range addrs {
				msg.Cc = append(msg.Cc, Address{Name: a.Name, Email: a.Address})
			}
		}
	}

	body, degraded := messageBody(raw)
	msg.BodyDegraded = degraded
	msg.Text = body.text
	if body.html != "" {
		msg.HTML = body.html
	}

	msg.Attachments = messageAttachments(raw)
	if msg.Text == "" && msg.HTML != "" {
		msg.Text = StripHTML(msg.HTML)
	}
	if msg.Attachments == nil {
		msg.Attachments = []Attachment{}
	}
}

// maxBodyBytes caps the text and HTML a message's body may take in all.
const maxBodyBytes = 8 << 20

// mailBody is the readable body of a message or of one MIME entity in it.
type mailBody struct {
	text string // text/plain
	html string // text/html
}

// messageBody collects a message's text and HTML body from its MIME tree. The body can come in several inline parts:
// Apple Mail on iPhone and Mac splits it around every file or photo placed in the text (multipart/mixed {text, image,
// text}, or multipart/related {html, image, html}), so the parts of a mixed or related entity are joined in order
// (RFC 2046 5.1.3). The parts of a multipart/alternative are renderings of the same content (5.1.4): one of each kind
// is kept, so nothing is doubled. go-message's mail.Reader flattens the tree and loses that difference, hence the walk.
func messageBody(raw []byte) (mailBody, bool) {
	e, err := gomessage.Read(bytes.NewReader(raw))
	if e == nil || (err != nil && !gomessage.IsUnknownCharset(err)) {
		return mailBody{}, true // what gomail.CreateReader gives up on, as the attachment walk does
	}
	w := bodyWalk{left: maxBodyBytes, scanLeft: maxBodyBytes, degraded: err != nil}
	body := w.entity(e, 0)
	if body.text == "" {
		body.text = w.namedText
	}
	if body.html == "" {
		body.html = w.namedHTML
	}
	return body, w.degraded
}

// bodyWalk is one walk of messageBody.
type bodyWalk struct {
	degraded             bool
	scanLeft             int    // shared lookahead for conflicting multipart declarations
	left                 int    // bytes the body may still take
	namedText, namedHTML string // the first named inline text/plain and text/html part, the body only when no other is
}

// entity returns e's body. A part in an unknown charset counts with its raw body; one in an unknown transfer encoding
// is skipped, as nextAttachment does.
func (w *bodyWalk) entity(e *gomessage.Entity, depth int) mailBody {
	if isFilePart(e.Header) {
		return mailBody{}
	}
	e = recoverMultipart(e, &w.scanLeft, false)
	if mr := e.MultipartReader(); mr != nil {
		if depth >= TextFromEntityMaxDepth {
			w.degraded = true
			return mailBody{}
		}
		mediaType, _, _ := e.Header.ContentType()
		alternative := mediaType == "multipart/alternative"
		var out mailBody
		for {
			p, err := mr.NextPart()
			if gomessage.IsUnknownEncoding(err) {
				w.degraded = true
				continue
			}
			if err != nil && err != io.EOF {
				w.degraded = true
			}
			if p == nil || (err != nil && !gomessage.IsUnknownCharset(err)) {
				return out // end of this multipart (or a truncated tail)
			}
			part := w.entity(p, depth+1)
			if alternative {
				if out.text == "" {
					out.text = part.text
				}
				if out.html == "" {
					out.html = part.html
				}
			} else {
				out.text = joinText(out.text, part.text)
				out.html += part.html
			}
		}
	}
	header := &gomail.AttachmentHeader{Header: e.Header}
	mediaType := PartType(header)
	isText, isHTML := strings.HasPrefix(mediaType, "text/plain"), strings.HasPrefix(mediaType, "text/html")
	if !isText && !isHTML {
		return mailBody{}
	}
	var decoded bytes.Buffer
	n, err := io.CopyN(&decoded, e.Body, int64(max(w.left, 0)))
	if err != nil && err != io.EOF {
		w.degraded = true
	} else if err == nil {
		if extra, peekErr := io.CopyN(io.Discard, e.Body, 1); extra > 0 || (peekErr != nil && peekErr != io.EOF) {
			w.degraded = true
		}
	}
	body := decoded.String()
	w.left -= int(n)
	if strings.TrimSpace(body) == "" {
		return mailBody{} // Apple Mail ends with an empty text part after a file
	}
	if PartName(header) != "" {
		// A text file shown inline (notes.txt): not part of the letter.
		if isText && w.namedText == "" {
			w.namedText = body
		}
		if isHTML && w.namedHTML == "" {
			w.namedHTML = body
		}
		return mailBody{}
	}
	if isText {
		return mailBody{text: body}
	}
	return mailBody{html: body}
}

// joinText joins two pieces of a plain text body, on a new line when neither side has one (a file or photo sat
// between them).
func joinText(a, b string) string {
	if a == "" || b == "" || strings.HasSuffix(a, "\n") || strings.HasPrefix(b, "\n") || strings.HasPrefix(b, "\r\n") {
		return a + b
	}
	return a + "\n" + b
}

// readMailHeader parses just the header block of a raw message. When gomessage.Read returns a non-nil
// entity alongside an unknown-charset or unknown-encoding error, the headers themselves parsed cleanly.
func readMailHeader(raw []byte) (gomail.Header, error) {
	e, err := gomessage.Read(bytes.NewReader(raw))
	if e == nil {
		return gomail.Header{}, err
	}
	return gomail.Header{Header: e.Header}, nil
}

// SetFlags updates seen / flagged for one message.
func (s *IMAP) SetFlags(ctx context.Context, accountID string, uid uint32, req SetFlagsRequest) error {
	if uid == 0 {
		return errors.New("invalid uid")
	}
	a, err := s.host.Account(accountID)
	if err != nil {
		return err
	}
	mailbox := req.Mailbox
	if mailbox == "" {
		mailbox = "INBOX"
	}
	return s.withConn(ctx, a, "set flags "+mailbox, func(c *imapclient.Client) error {
		sel, err := c.Select(mailbox, nil).Wait()
		if err != nil {
			return FailedAt("select "+mailbox, err)
		}
		if req.UIDValidity != 0 && sel.UIDValidity != req.UIDValidity {
			return FailedAt("select "+mailbox, &UIDValidityError{Mailbox: mailbox, Expected: req.UIDValidity, Actual: sel.UIDValidity})
		}
		set := imap.UIDSetNum(imap.UID(uid))
		if req.Seen != nil {
			if err := storeFlag(c, set, imap.FlagSeen, *req.Seen); err != nil {
				return err
			}
		}
		if req.Flagged != nil {
			if err := storeFlag(c, set, imap.FlagFlagged, *req.Flagged); err != nil {
				return err
			}
		}
		return nil
	})
}

func storeFlag(c *imapclient.Client, set imap.UIDSet, flag imap.Flag, on bool) error {
	op := imap.StoreFlagsAdd
	if !on {
		op = imap.StoreFlagsDel
	}
	_, err := c.Store(set, &imap.StoreFlags{Op: op, Silent: true, Flags: []imap.Flag{flag}}, nil).Collect()
	return err
}
