package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

const (
	// defaultMaxListHeaderBytes caps the Content-Type/Content-Transfer-Encoding
	// header bytes retained per message during mailbox listing.
	defaultMaxListHeaderBytes = 16 << 10
	// defaultMaxListSectionDrainBytes caps how many bytes a single list body
	// section literal may stream before aborting and discarding the connection.
	defaultMaxListSectionDrainBytes = 64 << 10
)

func (s *IMAP) listSectionLimits() (keepHeader, drainLimit, msgLimit int64) {
	keepHeader = s.limits.MaxListHeaderBytes
	if keepHeader <= 0 {
		keepHeader = defaultMaxListHeaderBytes
	}
	drainLimit = s.limits.MaxListSectionDrainBytes
	if drainLimit <= 0 {
		drainLimit = defaultMaxListSectionDrainBytes
	}
	if drainLimit < keepHeader {
		drainLimit = keepHeader
	}
	msgLimit = max(int64(128<<10), drainLimit*2)
	return keepHeader, drainLimit, msgLimit
}

var defaultLocalScan = LocalScan{Batch: 100, Budget: 2000, Time: 6 * time.Second}
var defaultPageFetch = PageFetch{Batch: 50, Reserve: 6 * time.Second}

// pageFetchLimits is s.limits.Fetch with the defaults filled in (a zero IMAP has none).
func (s *IMAP) pageFetchLimits() PageFetch {
	l := s.limits.Fetch
	if l.Batch <= 0 {
		l.Batch = defaultPageFetch.Batch
	}
	if l.Reserve <= 0 {
		l.Reserve = defaultPageFetch.Reserve
	}
	return l
}

// ListMessages lists messages of one mailbox, or of every account's inbox when
// opts.AccountID is empty.
func (s *IMAP) ListMessages(ctx context.Context, opts ListOptions) (*ListResult, error) {
	limit := opts.Limit
	switch {
	case limit <= 0:
		limit = defaultListLimit
	case limit > maxListLimit:
		limit = maxListLimit
	}
	mailbox := opts.Mailbox // an IMAP folder name can contain leading or trailing spaces
	if mailbox == "" {
		mailbox = "INBOX"
	}

	if opts.AccountID != "" {
		a, err := s.host.Account(opts.AccountID.String())
		if err != nil {
			return nil, err
		}
		return s.listOne(ctx, a, mailbox, limit, opts.BeforeUID, opts.Query)
	}

	accounts := s.host.Accounts()

	type result struct {
		res *ListResult
		err error
	}
	results := make([]result, len(accounts))
	var wg sync.WaitGroup
	for i, a := range accounts {
		wg.Add(1)
		go func(i int, a *MailAccount) {
			defer wg.Done()
			res, err := s.listOne(ctx, a, "INBOX", limit, opts.BeforeUID, opts.Query)
			results[i] = result{res, err}
		}(i, a)
	}
	wg.Wait()
	// A caller that gave up must not receive another account's completed page as a success.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var all []MailSummary
	hasMore, headersOnly := false, false
	hasErr := false
	for _, r := range results {
		if r.err != nil {
			hasErr = true
			if errors.Is(r.err, context.DeadlineExceeded) {
				if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
					return nil, context.DeadlineExceeded
				}
			}
			continue
		}
		all = append(all, r.res.Messages...)
		hasMore = hasMore || r.res.HasMore
		headersOnly = headersOnly || r.res.HeadersOnly
	}
	if hasErr {
		// Never expose an incomplete merged page as a success, including to older clients which do not
		// understand partial-result metadata. Upstream error text can contain account or credential data.
		return nil, ErrIncompleteSearch
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Date != all[j].Date {
			return all[i].Date > all[j].Date // RFC3339 sorts lexicographically
		}
		if all[i].UID != all[j].UID {
			return all[i].UID > all[j].UID
		}
		if all[i].AccountID != all[j].AccountID {
			return all[i].AccountID < all[j].AccountID
		}
		return all[i].Mailbox < all[j].Mailbox
	})
	if len(all) > limit {
		all = all[:limit]
		hasMore = true
	}
	// No NextBeforeUID here: UIDs belong to one mailbox, so there is no single place to continue.
	return &ListResult{Messages: all, HasMore: hasMore, HeadersOnly: headersOnly}, nil
}

// uidSearch is what a search found: the matching UIDs, ascending.
type uidSearch struct {
	uids []imap.UID
	// scannedTo is set when a local search stopped before the oldest message: it is the lowest UID looked at, and
	// the messages below it have not been looked at yet.
	scannedTo imap.UID
	// headersOnly: the headers were matched here (searchLocally).
	headersOnly bool
}

// searchUIDs finds the messages below beforeUID that match query (all of them for an empty query). want is how many
// matches the caller can use (a page and one more); only a local search stops early on it, or at the page's
// deadline (LocalScan.Time after started, when the page's IMAP work began).
func (s *IMAP) searchUIDs(ctx context.Context, c *imapclient.Client, a *MailAccount, mailbox string, beforeUID uint32, query string, want int, started time.Time) (uidSearch, error) {
	if beforeUID == 1 {
		return uidSearch{}, nil
	}
	if query != "" && a.Provider == ProviderGmail {
		// Gmail query syntax needs X-GM-RAW, which the IMAP client library
		// cannot express; use a short-lived raw connection.
		uids, err := s.GmailSearch(ctx, a, mailbox, query, beforeUID)
		if err == nil {
			return uidSearch{uids: uids}, nil
		}
		if abortErr := searchAbortError(ctx, err); abortErr != nil {
			return uidSearch{}, abortErr
		}
		s.host.Logf("mail: X-GM-RAW search failed, falling back to TEXT search")
	}
	// QQ Mail may stall on non-ASCII TEXT or return every UID for ASCII.
	// Check the actual server, since account domains can override the preset.
	host := strings.TrimSuffix(strings.TrimSpace(a.IMAPHost), ".")
	if query != "" && a.Provider != ProviderGmail && strings.EqualFold(host, qqPreset().IMAPHost) {
		return s.searchLocally(c, beforeUID, query, want, started)
	}
	criteria := belowUID(beforeUID)
	if query != "" {
		criteria.Text = append(criteria.Text, query)
	}
	data, err := c.UIDSearch(criteria, nil).Wait()
	if query != "" {
		// Not every server searches on its side: NetEase 163 answers every keyword SEARCH (TEXT, BODY, SUBJECT,
		// FROM, any language) with nothing, even for a word in the subject; others refuse some queries with NO.
		// Match the headers here then. A server that does search and found nothing costs one bounded scan.
		var ie *imap.Error
		switch {
		case err == nil && len(data.AllUIDs()) == 0:
			return s.searchLocally(c, beforeUID, query, want, started)
		case errors.As(err, &ie):
			s.host.Logf("mail: keyword search refused, matching headers locally: %v", err)
			return s.searchLocally(c, beforeUID, query, want, started)
		}
	}
	if err != nil {
		return uidSearch{}, err
	}
	uids := data.AllUIDs()
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	return uidSearch{uids: uids}, nil
}

// searchAbortError returns the context error when a Gmail search error must not
// fall back to TEXT search: the context has ended, its deadline has already been
// reached before ctx.Err() ran, or the search returned a context cancellation or
// deadline error.
func searchAbortError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
		return context.DeadlineExceeded
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// belowUID selects the messages with a UID lower than beforeUID (all of them for 0).
func belowUID(beforeUID uint32) *imap.SearchCriteria {
	criteria := &imap.SearchCriteria{}
	if beforeUID > 1 {
		var set imap.UIDSet
		set.AddRange(1, imap.UID(beforeUID-1))
		criteria.UID = append(criteria.UID, set)
	}
	return criteria
}

// localScanLimits is s.limits.Scan with the defaults filled in (a zero IMAP has none).
func (s *IMAP) localScanLimits() LocalScan {
	l := s.limits.Scan
	if l.Batch <= 0 {
		l.Batch = defaultLocalScan.Batch
	}
	if l.Budget <= 0 {
		l.Budget = defaultLocalScan.Budget
	}
	if l.Time <= 0 {
		l.Time = defaultLocalScan.Time
	}
	return l
}

// searchLocally matches query against the envelopes of the messages below beforeUID, newest first, in batches. It
// stops once it has want matches or when the page's budget (messages looked at, time) is spent; scannedTo then says
// where the next page continues.
func (s *IMAP) searchLocally(c *imapclient.Client, beforeUID uint32, query string, want int, started time.Time) (uidSearch, error) {
	if beforeUID == 1 {
		return uidSearch{headersOnly: true}, nil
	}
	data, err := c.UIDSearch(belowUID(beforeUID), nil).Wait()
	if err != nil {
		return uidSearch{}, err
	}
	all := data.AllUIDs()
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })

	limits := s.localScanLimits()
	terms := strings.Fields(strings.ToLower(query))
	out := uidSearch{headersOnly: true}
	deadline := started.Add(limits.Time)
	looked := 0
	end := len(all) // all[:end] is still to look at
	// The budget is checked after each batch, so every page looks at one batch at least and moves on.
	for end > 0 && len(out.uids) < want {
		n := min(limits.Batch, limits.Budget-looked, end)
		var set imap.UIDSet
		set.AddNum(all[end-n : end]...)
		msgs, err := c.Fetch(set, &imap.FetchOptions{UID: true, Envelope: true}).Collect()
		if err != nil {
			return uidSearch{}, fmt.Errorf("fetch envelopes: %w", err)
		}
		for _, m := range msgs {
			if headerMatch(m.Envelope, terms) {
				out.uids = append(out.uids, m.UID)
			}
		}
		looked += n
		end -= n
		if looked >= limits.Budget || time.Now().After(deadline) {
			break
		}
	}
	if end > 0 {
		out.scannedTo = all[end] // the lowest UID looked at
	}
	sort.Slice(out.uids, func(i, j int) bool { return out.uids[i] < out.uids[j] })
	return out, nil
}

// headerMatch reports whether every term occurs, ignoring case, in the subject or in the name or address of a
// sender or recipient.
func headerMatch(env *imap.Envelope, terms []string) bool {
	if env == nil || len(terms) == 0 {
		return false
	}
	var b strings.Builder
	b.WriteString(env.Subject)
	for _, list := range [][]imap.Address{env.From, env.Sender, env.ReplyTo, env.To, env.Cc} {
		for _, addr := range list {
			b.WriteByte('\n')
			b.WriteString(addr.Name)
			b.WriteByte(' ')
			b.WriteString(addr.Addr())
		}
	}
	hay := strings.ToLower(b.String())
	for _, t := range terms {
		if !strings.Contains(hay, t) {
			return false
		}
	}
	return true
}

// listOne pages one mailbox of one account.
func (s *IMAP) listOne(ctx context.Context, a *MailAccount, mailbox string, limit int, beforeUID uint32, query string) (*ListResult, error) {
	op := "list " + mailbox
	if query != "" {
		op = "search " + mailbox
	}
	// Resume the page on a new login as long as UIDVALIDITY agrees. Repeating the search can lose the connection
	// again (seen with QQ Mail), and refetching completed batches wastes time on slow servers.
	var (
		res              *ListResult
		uids             []imap.UID
		nextBatch        int
		doneUIDs         map[imap.UID]struct{}
		noSectionUIDs    map[imap.UID]struct{}
		sectionOverflows int
	)
	defaultBodySections := []*imap.FetchItemBodySection{
		{Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"Content-Type", "Content-Transfer-Encoding"}, Peek: true},
		{Specifier: imap.PartSpecifierText, Partial: &imap.SectionPartial{Offset: 0, Size: SnippetBytes}, Peek: true},
	}
	options := imap.FetchOptions{
		UID:           true,
		Envelope:      true,
		Flags:         true,
		InternalDate:  true,
		RFC822Size:    true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
		BodySection:   defaultBodySections,
	}
	err := s.withConnAt(ctx, a, op, func(c *imapclient.Client, deadline time.Time) error {
		// When the operation began, connecting included (a cold login to a slow server takes seconds), and not again
		// on a retry: the page's time counts from here. A sooner context deadline makes it earlier, which is safe.
		started := deadline.Add(-NetworkTimeout)
		sel, err := c.Select(mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			return FailedAt("select "+mailbox, err)
		}
		if res == nil || res.UIDValidity != sel.UIDValidity {
			searchCtx := ctx
			var cancelSearch context.CancelFunc
			if d, ok := ctx.Deadline(); !ok || deadline.Before(d) {
				searchCtx, cancelSearch = context.WithDeadline(ctx, deadline)
			}
			found, err := s.searchUIDs(searchCtx, c, a, mailbox, beforeUID, query, limit+1, started)
			if cancelSearch != nil {
				cancelSearch()
			}
			if err != nil {
				return FailedAt("search", err)
			}
			uids, nextBatch = found.uids, 0
			noSectionUIDs = nil
			sectionOverflows = 0
			options.BodySection = defaultBodySections
			res = &ListResult{Messages: []MailSummary{}, HeadersOnly: found.headersOnly, UIDValidity: sel.UIDValidity, UIDNext: uint32(sel.UIDNext)}
			switch {
			case len(uids) > limit:
				uids = slices.Clone(uids[len(uids)-limit:])
				res.HasMore, res.NextBeforeUID = true, uint32(uids[0])
			case found.scannedTo > 0:
				// A local search ran out of its page's Budget: carry on below the last message it looked at.
				res.HasMore, res.NextBeforeUID = true, uint32(found.scannedTo)
			}
			doneUIDs = make(map[imap.UID]struct{}, len(uids))
			sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
		}

		appendSummaries := func(msgs []*imapclient.FetchMessageBuffer, allow map[imap.UID]struct{}) {
			for _, m := range msgs {
				if m.UID != 0 {
					if allow != nil {
						if _, ok := allow[m.UID]; !ok {
							continue
						}
					}
					if _, seen := doneUIDs[m.UID]; seen {
						continue
					}
					doneUIDs[m.UID] = struct{}{}
				} else if allow != nil {
					continue
				}
				res.Messages = append(res.Messages, SummaryFrom(a, mailbox, m))
			}
		}

		// Newest first, a batch at a time: a slow server (NetEase 163 takes seconds for a batch of old mail) could
		// otherwise run the page past its deadline. Once little time is left the page ends here and the rest comes
		// with the next one.
		fetch := s.pageFetchLimits()
		for i := nextBatch; i < len(uids); i += fetch.Batch {
			// The first batch on a connection is new work or the retry of an already started batch.
			if i > nextBatch && time.Now().After(deadline.Add(-fetch.Reserve)) {
				res.HasMore, res.NextBeforeUID = true, uint32(uids[i-1])
				break
			}
			batchUIDs := uids[i:min(i+fetch.Batch, len(uids))]
			var withoutSection, withSection []imap.UID
			for _, u := range batchUIDs {
				if _, done := doneUIDs[u]; done {
					continue
				}
				if options.BodySection == nil {
					withoutSection = append(withoutSection, u)
				} else if _, skip := noSectionUIDs[u]; skip {
					withoutSection = append(withoutSection, u)
				} else {
					withSection = append(withSection, u)
				}
			}
			if len(withoutSection) > 0 {
				noSecOpts := options
				noSecOpts.BodySection = nil
				var set imap.UIDSet
				set.AddNum(withoutSection...)
				msgs, _, _, err := s.fetchListBatch(a.ID.String(), c, set, &noSecOpts)
				if err != nil {
					nextBatch = i
					if options.BodyStructure != nil && Ended(c) && bodyStructureDecodeError(err) {
						options.BodyStructure = nil
						return &reconnectForFallback{FailedAt("fetch", err)}
					}
					return FailedAt("fetch", err)
				}
				appendSummaries(msgs, nil)
			}
			if len(withSection) > 0 {
				var set imap.UIDSet
				set.AddNum(withSection...)
				msgs, badUID, sectionOverflow, err := s.fetchListBatch(a.ID.String(), c, set, &options)
				if err != nil {
					nextBatch = i
					if sectionOverflow && options.BodySection != nil {
						requested := make(map[imap.UID]struct{}, len(withSection))
						for _, u := range withSection {
							requested[u] = struct{}{}
						}
						appendSummaries(msgs, requested)
						if badUID == 0 && len(withSection) == 1 {
							badUID = withSection[0]
						}
						_, badInRequested := requested[badUID]
						// Isolate only the offending UID (or failing batch if UID was not
						// received before the overflowing literal) on the first section
						// overflow, preserving previews for healthy messages on the same page.
						// Fall back page-wide on a second section overflow (e.g. a server
						// ignoring Partial on every message) so listing still finishes within
						// the fixed ConnTries+maxFallbackReconnects budget even after both a
						// transport retry and a BODYSTRUCTURE fallback.
						firstOverflow := sectionOverflows == 0
						sectionOverflows++
						switch {
						case firstOverflow && badUID != 0 && badInRequested:
							if noSectionUIDs == nil {
								noSectionUIDs = make(map[imap.UID]struct{})
							}
							noSectionUIDs[badUID] = struct{}{}
						case firstOverflow:
							if noSectionUIDs == nil {
								noSectionUIDs = make(map[imap.UID]struct{}, len(withSection))
							}
							for _, u := range withSection {
								if _, done := doneUIDs[u]; !done {
									noSectionUIDs[u] = struct{}{}
								}
							}
						default:
							options.BodySection = nil
						}
						return &reconnectForFallback{FailedAt("fetch", err)}
					}
					if options.BodyStructure != nil && Ended(c) && bodyStructureDecodeError(err) {
						// Omit optional attachment metadata for this batch and the rest of this page. Attachment detection
						// needs part metadata. Opening the message still reads the full MIME tree.
						options.BodyStructure = nil
						return &reconnectForFallback{FailedAt("fetch", err)}
					}
					return FailedAt("fetch", err)
				}
				appendSummaries(msgs, nil)
			}
		}
		sort.SliceStable(res.Messages, func(i, j int) bool {
			return res.Messages[i].UID > res.Messages[j].UID
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// fetchListBatch streams one summary batch with FetchCommand.Next(), capping
// every header/body literal so an oversized header or server ignoring partial
// ranges cannot exhaust memory. On a section overflow, it returns messages
// completed before the overflowing item alongside the offending UID so listOne
// can isolate that message without stripping previews from healthy siblings.
func (s *IMAP) fetchListBatch(accountID string, c *imapclient.Client, set imap.UIDSet, options *imap.FetchOptions) ([]*imapclient.FetchMessageBuffer, imap.UID, bool, error) {
	keepHeader, drainLimit, msgLimit := s.listSectionLimits()
	fetch := c.Fetch(set, options)
	var batch []*imapclient.FetchMessageBuffer
	for msg := fetch.Next(); msg != nil; msg = fetch.Next() {
		buf := &imapclient.FetchMessageBuffer{SeqNum: msg.SeqNum}
		msgLeft := msgLimit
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
			case imapclient.FetchItemDataBodyStructure:
				buf.BodyStructure = item.BodyStructure
			case imapclient.FetchItemDataBodySection:
				var keep int64
				if item.Section != nil {
					switch item.Section.Specifier {
					case imap.PartSpecifierHeader:
						keep = keepHeader
					case imap.PartSpecifierText:
						keep = SnippetBytes
					}
				}
				readLimit := min(drainLimit, msgLeft)
				var data []byte
				if item.Literal != nil {
					kept, consumed, exceeded, rerr := readCappedAndDrainLiteral(item.Literal, keep, readLimit)
					if rerr != nil {
						<-c.Closed()
						return nil, 0, false, rerr
					}
					if exceeded {
						s.abortFetch(accountID, c, fetch, msg, item.Literal, consumed)
						return batch, buf.UID, true, &MessageTooLargeError{Size: item.Literal.Size(), Limit: readLimit}
					}
					msgLeft -= consumed
					if item.Section != nil && item.Section.Specifier == imap.PartSpecifierHeader && consumed > keep {
						kept = terminateTruncatedHeader(kept)
					}
					data = kept
				}
				buf.BodySection = append(buf.BodySection, imapclient.FetchBodySectionBuffer{
					Section: item.Section,
					Bytes:   data,
				})
			case imapclient.FetchItemDataBinarySection:
				if item.Literal != nil {
					readLimit := min(drainLimit, msgLeft)
					_, consumed, exceeded, rerr := readCappedAndDrainLiteral(item.Literal, 0, readLimit)
					if rerr != nil {
						<-c.Closed()
						return nil, 0, false, rerr
					}
					if exceeded {
						s.abortFetch(accountID, c, fetch, msg, item.Literal, consumed)
						return batch, buf.UID, true, &MessageTooLargeError{Size: item.Literal.Size(), Limit: readLimit}
					}
					msgLeft -= consumed
				}
			}
		}
		batch = append(batch, buf)
	}
	if err := fetch.Close(); err != nil {
		return nil, 0, false, err
	}
	return batch, 0, false, nil
}

// terminateTruncatedHeader trims a truncated header slice to its last complete
// line and ensures a blank-line separator so Snippet() does not parse leading
// body lines as headers.
func terminateTruncatedHeader(b []byte) []byte {
	idx := bytes.LastIndexByte(b, '\n')
	if idx < 0 {
		return []byte("\r\n")
	}
	b = b[:idx+1]
	if bytes.HasSuffix(b, []byte("\r\n\r\n")) || bytes.HasSuffix(b, []byte("\n\n")) {
		return b
	}
	out := make([]byte, len(b)+2)
	copy(out, b)
	out[len(b)] = '\r'
	out[len(b)+1] = '\n'
	return out
}

// go-imap flattens decoder errors to text. A BODYSTRUCTURE error inside readBody is often labeled with a body-type
// context, but a bad opening token or trailing syntax can have only the response-data and imapwire contexts.
// A socket failure mid-structure shares the body-type context without the syntax error.
func bodyStructureDecodeError(err error) bool {
	detail, ok := strings.CutPrefix(err.Error(), "in response-data: ")
	return ok && (strings.HasPrefix(detail, "imapwire: ") || strings.HasPrefix(detail, "in body-type-") &&
		(strings.Contains(detail, ": imapwire: ") || strings.Contains(detail, ": in body-fld-param: ")))
}

// SummaryFrom converts one fetched message into a summary row.
func SummaryFrom(a *MailAccount, mailbox string, m *imapclient.FetchMessageBuffer) MailSummary {
	sum := envelopeSummary(a, mailbox, m)
	sum.HasAttach = BodyStructureHasAttachments(m.BodyStructure)
	sum.Snippet = SnippetOf(m.BodySection)
	return sum
}

func envelopeSummary(a *MailAccount, mailbox string, m *imapclient.FetchMessageBuffer) MailSummary {
	sum := MailSummary{
		AccountID: a.ID,
		Mailbox:   mailbox,
		UID:       uint32(m.UID),
		Seen:      hasFlag(m.Flags, imap.FlagSeen),
		Answered:  hasFlag(m.Flags, imap.FlagAnswered),
		Flagged:   hasFlag(m.Flags, imap.FlagFlagged),
	}
	if m.Envelope != nil {
		sum.Subject = m.Envelope.Subject
		sum.MessageID = MailMessageID(m.Envelope.MessageID)
		sum.From = FirstAddress(m.Envelope.From)
		for _, addr := range m.Envelope.To {
			if e := addr.Addr(); e != "" {
				sum.To = append(sum.To, Address{Name: addr.Name, Email: e})
			}
		}
		date := m.Envelope.Date
		if date.IsZero() {
			date = m.InternalDate
		}
		if !date.IsZero() {
			sum.Date = date.UTC().Format(time.RFC3339)
		}
	} else if !m.InternalDate.IsZero() {
		sum.Date = m.InternalDate.UTC().Format(time.RFC3339)
	}
	return sum
}

func FirstAddress(addrs []imap.Address) Address {
	for _, addr := range addrs {
		if e := addr.Addr(); e != "" {
			return Address{Name: addr.Name, Email: e}
		}
	}
	return Address{}
}

func hasFlag(flags []imap.Flag, want imap.Flag) bool {
	for _, f := range flags {
		if f == want {
			return true
		}
	}
	return false
}

// BodyStructureHasAttachments reports whether any part is an attachment: marked attachment, marked inline but a named
// file that is neither text nor an image (as nextAttachment reads it), or unmarked, named and not text.
func BodyStructureHasAttachments(bs imap.BodyStructure) bool {
	if bs == nil {
		return false
	}
	found := false
	bs.Walk(func(path []int, part imap.BodyStructure) bool {
		if found {
			return false
		}
		single, ok := part.(*imap.BodyStructureSinglePart)
		if !ok {
			return true
		}
		mediaType := single.MediaType()
		named := hasNamedParam(single.Params, "name")
		if disp := single.Disposition(); disp != nil {
			named = named || hasNamedParam(disp.Params, "filename")
			switch headerToken(disp.Value) {
			case "attachment":
				found = true
				return false
			case "inline":
				found = named && !staysInline(mediaType)
				return !found
			}
		}
		if named && !strings.HasPrefix(mediaType, "text/") {
			found = true
			return false
		}
		return true
	})
	return found
}

// hasNamedParam reports whether BODYSTRUCTURE parameters carry a non-empty key in any form: servers may pass the
// RFC 2231 key*= and key*0= forms through undecoded.
func hasNamedParam(params map[string]string, key string) bool {
	if len(params) == 0 {
		return false
	}
	resolved, _ := MapParams(params)
	return resolved[key] != ""
}

// SnippetOf turns the fetched header + body sections into a short preview.
func SnippetOf(sections []imapclient.FetchBodySectionBuffer) string {
	var header, body []byte
	for _, sec := range sections {
		if sec.Section == nil {
			continue
		}
		switch sec.Section.Specifier {
		case imap.PartSpecifierHeader:
			header = sec.Bytes
		case imap.PartSpecifierText:
			body = sec.Bytes
		}
	}
	return Snippet(header, body, len(body) >= SnippetBytes, SnippetRunes)
}
