package mail

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"mime/quotedprintable"
	"strings"
	"testing"
	"unicode/utf8"
)

func propertySeeds() []uint64 {
	return []uint64{
		0x1001, 0x2002, 0x3003, 0x4004,
		0x5005, 0x6006, 0x7007, 0x8008,
		0x9009, 0xa00a, 0xb00b, 0xc00c,
		0xd00d, 0xe00e, 0xf00f, 0x12345678,
	}
}

func TestMIMEBoundedParsingProperties(t *testing.T) {
	seeds := propertySeeds()
	if len(seeds) < 12 {
		t.Fatalf("need at least 12 seeds, got %d", len(seeds))
	}

	var (
		totalCases             int
		plainSeen              int
		htmlSeen               int
		attachmentsSeen        int
		exactDepthPassSeen     int
		depthDegradedSeen      int
		recoveredMultipartSeen int
		unknownEncSkippedSeen  int
		truncatedSnippetsSeen  int
		malformedParamsSeen    int
		htmlOnlyStrippedSeen   int
	)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		for iter := range 24 {
			totalCases++
			kind := iter % 8
			raw, header, body, token := buildGeneratedMIME(rng, kind, seed, iter)

			var msg MailMessage
			ParseMessage(raw, &msg)

			if len(msg.Text) > maxBodyBytes {
				t.Fatalf("seed=%#x iter=%d len(Text)=%d exceeds %d", seed, iter, len(msg.Text), maxBodyBytes)
			}
			if len(msg.HTML) > maxBodyBytes {
				t.Fatalf("seed=%#x iter=%d len(HTML)=%d exceeds %d", seed, iter, len(msg.HTML), maxBodyBytes)
			}
			if msg.Attachments == nil {
				t.Fatalf("seed=%#x iter=%d Attachments slice is nil", seed, iter)
			}
			for _, att := range msg.Attachments {
				if _, err := attachmentIndex(att.ID.String()); err != nil {
					t.Fatalf("seed=%#x iter=%d invalid attachment id %q: %v", seed, iter, att.ID, err)
				}
				if att.Size < 0 {
					t.Fatalf("seed=%#x iter=%d negative attachment size %d", seed, iter, att.Size)
				}
				if strings.ContainsAny(att.Mime, ";\r\n") {
					t.Fatalf("seed=%#x iter=%d leaked raw params in Mime %q", seed, iter, att.Mime)
				}
			}

			if strings.TrimSpace(msg.Text) != "" {
				plainSeen++
			}
			if strings.TrimSpace(msg.HTML) != "" {
				htmlSeen++
			}
			if len(msg.Attachments) > 0 {
				attachmentsSeen++
			}

			switch kind {
			case 3:
				// Alternates exact boundary depth (TextFromEntityMaxDepth-1, passes) vs exceeded (TextFromEntityMaxDepth+1+, degrades).
				if iter/8 == 0 {
					if msg.BodyDegraded || !strings.Contains(msg.Text, "deep-leaf-"+token) {
						t.Fatalf("seed=%#x iter=%d exact-depth message degraded=%v text=%q", seed, iter, msg.BodyDegraded, msg.Text)
					}
					exactDepthPassSeen++
				} else {
					if !msg.BodyDegraded || strings.Contains(msg.Text, "deep-leaf-"+token) {
						t.Fatalf("seed=%#x iter=%d over-depth message degraded=%v text=%q", seed, iter, msg.BodyDegraded, msg.Text)
					}
					depthDegradedSeen++
				}
			case 4:
				if !strings.Contains(msg.Text, "recovered-leaf "+token) {
					t.Fatalf("seed=%#x iter=%d multipart recovery failed: text=%q", seed, iter, msg.Text)
				}
				recoveredMultipartSeen++
			case 5:
				if !msg.BodyDegraded || !strings.Contains(msg.Text, "after-unknown-enc "+token) || strings.Contains(msg.Text, "unreadable") {
					t.Fatalf("seed=%#x iter=%d unknown transfer encoding handling: degraded=%v text=%q", seed, iter, msg.BodyDegraded, msg.Text)
				}
				unknownEncSkippedSeen++
			case 6:
				if strings.Contains(msg.Text, "hidden comment") || strings.Contains(msg.Text, "SecretTitle") || !strings.Contains(msg.Text, "Visible & "+token) {
					t.Fatalf("seed=%#x iter=%d HTML-only stripping failed: text=%q", seed, iter, msg.Text)
				}
				htmlOnlyStrippedSeen++
			case 7:
				if len(msg.Attachments) != 1 || msg.Attachments[0].Filename != "report "+token+".bin" || msg.Attachments[0].Mime != "application/octet-stream" {
					t.Fatalf("seed=%#x iter=%d RFC 2231 / malformed params = %+v", seed, iter, msg.Attachments)
				}
				malformedParamsSeen++
			}

			// TextFromRaw must never panic, stay bounded, and preserve hidden-block stripping on HTML-only mail.
			extracted := TextFromRaw(raw)
			if len(extracted) > 8<<10 {
				t.Fatalf("seed=%#x iter=%d TextFromRaw len=%d exceeds 8 KiB", seed, iter, len(extracted))
			}
			if kind == 6 && (strings.Contains(extracted, "hidden comment") || strings.Contains(extracted, "SecretTitle") || !strings.Contains(extracted, "Visible & "+token)) {
				t.Fatalf("seed=%#x iter=%d TextFromRaw HTML-only = %q", seed, iter, extracted)
			}

			// Snippet must honor rune cap, collapse whitespace, and remain valid UTF-8 on arbitrary byte cuts.
			maxRunes := 10 + rng.IntN(24)
			cutLen := len(body)
			if cutLen > 12 {
				cutLen = 8 + rng.IntN(cutLen-8)
			}
			snip := Snippet(header, body[:cutLen], true, maxRunes)
			if utf8.RuneCountInString(snip) > maxRunes {
				t.Fatalf("seed=%#x iter=%d Snippet runes=%d > %d: %q", seed, iter, utf8.RuneCountInString(snip), maxRunes, snip)
			}
			if strings.ContainsAny(snip, "\r\n\t") || strings.Contains(snip, "  ") || strings.HasPrefix(snip, " ") {
				t.Fatalf("seed=%#x iter=%d Snippet unnormalized whitespace: %q", seed, iter, snip)
			}
			if !utf8.ValidString(snip) {
				t.Fatalf("seed=%#x iter=%d Snippet invalid UTF-8: %q", seed, iter, snip)
			}
			if snip != "" && (utf8.RuneCountInString(snip) == maxRunes || cutLen < len(body)) {
				truncatedSnippetsSeen++
			}
		}
	}

	if totalCases < 12*24 {
		t.Fatalf("totalCases=%d, want >= %d", totalCases, 12*24)
	}
	for name, count := range map[string]int{
		"plainSeen":              plainSeen,
		"htmlSeen":               htmlSeen,
		"attachmentsSeen":        attachmentsSeen,
		"exactDepthPassSeen":     exactDepthPassSeen,
		"depthDegradedSeen":      depthDegradedSeen,
		"recoveredMultipartSeen": recoveredMultipartSeen,
		"unknownEncSkippedSeen":  unknownEncSkippedSeen,
		"truncatedSnippetsSeen":  truncatedSnippetsSeen,
		"malformedParamsSeen":    malformedParamsSeen,
		"htmlOnlyStrippedSeen":   htmlOnlyStrippedSeen,
	} {
		if count < len(seeds) {
			t.Fatalf("anti-vacuity gate failed: %s=%d, want >= %d", name, count, len(seeds))
		}
	}
}

func buildGeneratedMIME(rng *rand.Rand, kind int, seed uint64, iter int) (raw, header, body []byte, token string) {
	token = fmt.Sprintf("tok-%x-%d-%d", seed&0xffff, iter, rng.IntN(900)+100)
	noise := strings.Repeat("word ", 2+rng.IntN(5))
	switch kind {
	case 0: // Plain UTF-8 quoted-printable with multi-byte UTF-8 and line breaks
		header = []byte("From: a@example.com\r\nTo: b@example.com\r\nSubject: Plain " + token + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		var qp bytes.Buffer
		w := quotedprintable.NewWriter(&qp)
		_, _ = fmt.Fprintf(w, "Hello %s %s \u2014 caf\u00e9 line %d\r\nSecond line with unicode \u4e2d\u6587.\r\n", token, noise, rng.IntN(1000))
		_ = w.Close()
		body = qp.Bytes()
	case 1: // multipart/alternative with randomized part order (text/html or html/text)
		b := fmt.Sprintf("alt-%x-%d-%d", seed&0xff, iter, rng.IntN(999))
		header = []byte("From: a@example.com\r\nSubject: Alt\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=\"" + b + "\"\r\n\r\n")
		textPart := "--" + b + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nplain " + token + " " + noise + "\r\n"
		htmlPart := "--" + b + "\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<style>h{color:red}</style><p>html " + token + " " + noise + "</p>\r\n"
		if rng.IntN(2) == 0 {
			body = []byte(textPart + htmlPart + "--" + b + "--\r\n")
		} else {
			body = []byte(htmlPart + textPart + "--" + b + "--\r\n")
		}
	case 2: // multipart/mixed with randomized base64 attachment payload
		b := fmt.Sprintf("mix-%x-%d-%d", seed&0xff, iter, rng.IntN(999))
		attPayload := fmt.Sprintf("file-data-%s-%d", token, rng.IntN(99999))
		header = []byte("From: a@example.com\r\nSubject: Mixed\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"" + b + "\"\r\n\r\n")
		body = []byte("--" + b + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nbody " + token + " " + noise + "\r\n" +
			"--" + b + "\r\nContent-Type: application/pdf; name=\"report.pdf\"\r\nContent-Disposition: attachment; filename=\"report.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
			base64.StdEncoding.EncodeToString([]byte(attPayload)) + "\r\n" +
			"--" + b + "--\r\n")
	case 3: // Exact depth boundary vs over-depth nested multiparts
		depth := TextFromEntityMaxDepth + 1 + rng.IntN(5)
		if iter/8 == 0 {
			depth = TextFromEntityMaxDepth - 1
		}
		var buf bytes.Buffer
		header = []byte("From: a@example.com\r\nSubject: Deep\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"d0\"\r\n\r\n")
		for d := range depth {
			fmt.Fprintf(&buf, "--d%d\r\nContent-Type: multipart/mixed; boundary=\"d%d\"\r\n\r\n", d, d+1)
		}
		fmt.Fprintf(&buf, "--d%d\r\nContent-Type: text/plain\r\n\r\ndeep-leaf-%s\r\n--d%d--\r\n", depth, token, depth)
		for d := depth - 1; d >= 0; d-- {
			fmt.Fprintf(&buf, "--d%d--\r\n", d)
		}
		body = buf.Bytes()
	case 4: // Mislabeled Content-Type / broken boundary triggering recoverMultipart
		actual := fmt.Sprintf("realb-%d-%d", iter, rng.IntN(999))
		header = []byte("From: a@example.com\r\nSubject: BrokenBoundary\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"declared-wrong\"\r\n\r\n")
		body = []byte("--" + actual + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nrecovered-leaf " + token + " " + noise + "\r\n--" + actual + "--\r\n")
	case 5: // Unknown transfer encoding skipped while healthy sibling part is extracted
		b := fmt.Sprintf("enc-%d-%d", iter, rng.IntN(999))
		header = []byte("From: a@example.com\r\nSubject: UnknownEnc\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"" + b + "\"\r\n\r\n")
		body = []byte("--" + b + "\r\nContent-Type: text/plain\r\nContent-Transfer-Encoding: x-alien-encoding\r\n\r\nunreadable\r\n" +
			"--" + b + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nafter-unknown-enc " + token + " " + noise + "\r\n" +
			"--" + b + "--\r\n")
	case 6: // HTML-only message with entities, comments, and unknown charset
		header = []byte("From: a@example.com\r\nSubject: HTMLOnly\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=x-unknown-cs\r\n\r\n")
		body = []byte("<!-- hidden comment --><title>SecretTitle</title><div>Visible &amp; " + token + " " + noise + "</div>")
	default: // Malformed Content-Type / RFC 2231 / unquoted attachment params
		b := fmt.Sprintf("param-%d-%d", iter, rng.IntN(999))
		header = []byte("From: a@example.com\r\nSubject: Params\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"" + b + "\"\r\n\r\n")
		body = []byte("--" + b + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nintro " + token + " " + noise + "\r\n" +
			"--" + b + "\r\nContent-Type: application/octet-stream; name=my report " + token + ".bin\r\n" +
			"Content-Disposition: attachment; filename*0*=utf-8''report%20; filename*1=" + token + ".bin\r\n\r\n" +
			"binary-content-" + token + "\r\n" +
			"--" + b + "--\r\n")
	}
	raw = append(append([]byte(nil), header...), body...)
	return raw, header, body, token
}

func TestHTMLStrippingBoundedProperties(t *testing.T) {
	seeds := propertySeeds()
	if len(seeds) < 12 {
		t.Fatalf("need at least 12 seeds, got %d", len(seeds))
	}

	var (
		totalCases         int
		scriptStripped     int
		styleStripped      int
		titleStripped      int
		commentStripped    int
		selfClosingKept    int
		unclosedTailCut    int
		visibleKept        int
		entityUnescaped    int
		nonASCIITagCase    int
		paddingDropped     int
		paddingInWord      int
		blockSeparated     int
		readableBulletSeen int
	)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed^0x55555555, seed))
		for iter := range 32 {
			totalCases++
			var sb strings.Builder
			hiddenSentinels := make([]string, 0, 5)

			visA := fmt.Sprintf("VIS_A_%x_%d_%d", seed&0xffff, iter, rng.IntN(900)+100)
			visB := fmt.Sprintf("VIS_B_%x_%d_%d", seed&0xffff, iter, rng.IntN(900)+100)
			visC := fmt.Sprintf("VIS_C_%x_%d_%d", seed&0xffff, iter, rng.IntN(900)+100)

			var (
				hasNonASCIIBeforeUpper bool
				hasScript              bool
				hasStyle               bool
				hasTitle               bool
				hasComment             bool
				hasSelfClosing         bool
				hasEntities            bool
				hasPadding             bool
				hasInWordPadding       bool
				hasUnclosedTail        bool
			)
			var scriptSec, styleSec, titleSec, commentSec, unclosedSec string

			// Place length-changing Unicode case runes + invalid UTF-8 BEFORE uppercase hidden tags
			// so asciiLower offset alignment is genuinely exercised.
			if iter%4 == 0 || rng.IntN(4) == 0 {
				sb.WriteString("\u0130\u212a\xff")
				hasNonASCIIBeforeUpper = true
			}

			// Randomize inclusion and order of hidden elements.
			blocks := []int{0, 1, 2, 3}
			rng.Shuffle(len(blocks), func(i, j int) { blocks[i], blocks[j] = blocks[j], blocks[i] })
			for _, bk := range blocks {
				switch bk {
				case 0:
					if iter%2 == 0 || hasNonASCIIBeforeUpper {
						scriptSec = fmt.Sprintf("HIDDEN_SCRIPT_%x_%d", seed&0xffff, iter)
						hiddenSentinels = append(hiddenSentinels, scriptSec)
						sb.WriteString(`<ScRiPt type="text/javascript" data-gt="a>b">` + scriptSec + `</sCrIpT>`)
						hasScript = true
					}
				case 1:
					if iter%3 == 0 || rng.IntN(3) == 0 {
						styleSec = fmt.Sprintf("HIDDEN_STYLE_%x_%d", seed&0xffff, iter)
						hiddenSentinels = append(hiddenSentinels, styleSec)
						sb.WriteString(`<STYLE media="all">body{content:"` + styleSec + `"}</STYLE>`)
						hasStyle = true
					}
				case 2:
					if iter%4 == 2 || rng.IntN(4) == 0 {
						titleSec = fmt.Sprintf("HIDDEN_TITLE_%x_%d", seed&0xffff, iter)
						hiddenSentinels = append(hiddenSentinels, titleSec)
						sb.WriteString(`<Title>` + titleSec + `</TITLE>`)
						hasTitle = true
					}
				case 3:
					if iter%5 == 0 || rng.IntN(4) == 0 {
						commentSec = fmt.Sprintf("HIDDEN_COMMENT_%x_%d", seed&0xffff, iter)
						hiddenSentinels = append(hiddenSentinels, commentSec)
						sb.WriteString(`<!-- ` + commentSec + ` -->`)
						hasComment = true
					}
				}
			}

			// Self-closing title/script must NOT swallow following visible text.
			if iter%6 == 0 || rng.IntN(6) == 0 {
				sb.WriteString(`<title/><script/>`)
				hasSelfClosing = true
			}

			// Adjacent block elements with NO literal spaces between tokens: tests real block separation.
			sb.WriteString(`<div data-q="x>y">`)
			if iter%3 == 1 || rng.IntN(3) == 0 {
				sb.WriteString(" \u200b\ufeff\u034f " + visA)
				hasPadding = true
			} else {
				sb.WriteString(visA)
			}
			sb.WriteString(`</div><div>` + visB)
			if iter%3 == 2 || rng.IntN(3) == 0 {
				sb.WriteString(` &amp; &lt;ok&gt; &#x2603;`)
				hasEntities = true
			}
			if iter%5 == 2 || rng.IntN(5) == 0 {
				sb.WriteString(" word\u200cjoin")
				hasInWordPadding = true
			}
			sb.WriteString(`</div><ul><li>` + visC + `</li></ul>`)

			// Unclosed trailing comment or style on some iterations.
			if iter%7 == 0 || rng.IntN(5) == 0 {
				unclosedSec = fmt.Sprintf("UNCLOSED_TAIL_%x_%d", seed&0xffff, iter)
				hiddenSentinels = append(hiddenSentinels, unclosedSec)
				if rng.IntN(2) == 0 {
					sb.WriteString("<!-- " + unclosedSec)
				} else {
					sb.WriteString("<STYLE>" + unclosedSec)
				}
				hasUnclosedTail = true
			}

			in := sb.String()
			stripped := StripHTML(in)
			plain := PlainText(in)
			readable := ReadableText(in)

			// Strict output length bound: StripHTML never expands beyond input byte length.
			if len(stripped) > len(in) {
				t.Fatalf("seed=%#x iter=%d len(StripHTML)=%d > len(in)=%d", seed, iter, len(stripped), len(in))
			}

			for _, sec := range hiddenSentinels {
				if strings.Contains(stripped, sec) || strings.Contains(plain, sec) || strings.Contains(readable, sec) {
					t.Fatalf("seed=%#x iter=%d hidden sentinel %q leaked into stripped=%q plain=%q readable=%q", seed, iter, sec, stripped, plain, readable)
				}
			}
			for _, vis := range []string{visA, visB, visC} {
				if !strings.Contains(stripped, vis) || !strings.Contains(plain, vis) || !strings.Contains(readable, vis) {
					t.Fatalf("seed=%#x iter=%d visible sentinel %q lost in stripped=%q plain=%q readable=%q", seed, iter, vis, stripped, plain, readable)
				}
			}
			// Verify real block separation without relying on literal spaces in source HTML.
			if strings.Contains(stripped, visA+visB) || strings.Contains(plain, visA+visB) {
				t.Fatalf("seed=%#x iter=%d adjacent block elements merged %s and %s in %q", seed, iter, visA, visB, stripped)
			}
			if !strings.Contains(plain, visA+" "+visB) {
				t.Fatalf("seed=%#x iter=%d expected space between %s and %s in PlainText=%q", seed, iter, visA, visB, plain)
			}
			blockSeparated++
			if !strings.Contains(readable, "\n\u2022 "+visC) {
				t.Fatalf("seed=%#x iter=%d ReadableText missing list bullet for %s: %q", seed, iter, visC, readable)
			}
			readableBulletSeen++
			visibleKept++

			// Post-call verified anti-vacuity counters (measured on actual parser output).
			if hasScript && !strings.Contains(stripped, scriptSec) {
				scriptStripped++
			}
			if hasStyle && !strings.Contains(stripped, styleSec) {
				styleStripped++
			}
			if hasTitle && !strings.Contains(stripped, titleSec) {
				titleStripped++
			}
			if hasComment && !strings.Contains(stripped, commentSec) {
				commentStripped++
			}
			if hasNonASCIIBeforeUpper && hasScript && !strings.Contains(stripped, scriptSec) && strings.Contains(stripped, visA) {
				nonASCIITagCase++
			}
			if hasSelfClosing && strings.Contains(stripped, visA) {
				selfClosingKept++
			}
			if hasUnclosedTail && !strings.Contains(stripped, unclosedSec) {
				unclosedTailCut++
			}
			if hasEntities {
				if strings.Contains(stripped, "&amp;") || strings.Contains(stripped, "&lt;") || strings.Contains(stripped, "&#x2603;") ||
					!strings.Contains(stripped, visB+" & <ok> \u2603") {
					t.Fatalf("seed=%#x iter=%d HTML entities not unescaped in %q", seed, iter, stripped)
				}
				entityUnescaped++
			}
			if hasPadding {
				if strings.ContainsRune(stripped, '\u200b') || strings.ContainsRune(stripped, '\ufeff') || strings.ContainsRune(stripped, '\u034f') {
					t.Fatalf("seed=%#x iter=%d whitespace-adjacent padding survived in %q", seed, iter, stripped)
				}
				paddingDropped++
			}
			if hasInWordPadding {
				if !strings.Contains(stripped, "word\u200cjoin") {
					t.Fatalf("seed=%#x iter=%d in-word ZWNJ unexpectedly dropped in %q", seed, iter, stripped)
				}
				paddingInWord++
			}

			if strings.ContainsAny(plain, "\r\n\t") || strings.Contains(plain, "  ") || plain != strings.TrimSpace(plain) {
				t.Fatalf("seed=%#x iter=%d PlainText unnormalized: %q", seed, iter, plain)
			}
			if strings.Contains(readable, "\r") || strings.Contains(readable, "\n\n\n") {
				t.Fatalf("seed=%#x iter=%d ReadableText unnormalized: %q", seed, iter, readable)
			}
		}
	}

	if totalCases < 12*32 {
		t.Fatalf("totalCases=%d, want >= %d", totalCases, 12*32)
	}
	for name, count := range map[string]int{
		"scriptStripped":     scriptStripped,
		"styleStripped":      styleStripped,
		"titleStripped":      titleStripped,
		"commentStripped":    commentStripped,
		"selfClosingKept":    selfClosingKept,
		"unclosedTailCut":    unclosedTailCut,
		"visibleKept":        visibleKept,
		"entityUnescaped":    entityUnescaped,
		"nonASCIITagCase":    nonASCIITagCase,
		"paddingDropped":     paddingDropped,
		"paddingInWord":      paddingInWord,
		"blockSeparated":     blockSeparated,
		"readableBulletSeen": readableBulletSeen,
	} {
		if count < len(seeds) {
			t.Fatalf("anti-vacuity gate failed: %s=%d, want >= %d", name, count, len(seeds))
		}
	}
}
