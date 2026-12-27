package program

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	bodyPageBytes = 6 << 10
	linkListBytes = 4 << 10
	linkCount     = 12
)

func writeMessageHeaders(b *strings.Builder, msg *MailMessage) {
	fmt.Fprintf(b, "From: %s <%s>\n", msg.From.Name, msg.From.Email)
	fmt.Fprintf(b, "To: %s\n", formatAddresses(msg.To))
	if len(msg.Cc) > 0 {
		fmt.Fprintf(b, "Cc: %s\n", formatAddresses(msg.Cc))
	}
	fmt.Fprintf(b, "Date: %s\nSubject: %s\nMessage-ID: <%s>\n", msg.Date, msg.Subject, msg.MessageID)
	if msg.InReplyTo != "" {
		fmt.Fprintf(b, "In-Reply-To: <%s>\n", msg.InReplyTo)
	}
	if len(msg.References) > 0 {
		fmt.Fprintf(b, "References: %s\n", strings.Join(wrapIDs(msg.References), " "))
	}
	if len(msg.Attachments) > 0 {
		b.WriteString("Attachments:\n")
		for _, att := range msg.Attachments {
			fmt.Fprintf(b, "- %s (%s, %d bytes) id=%s\n", att.Filename, att.Mime, att.Size, att.ID)
		}
	}
	b.WriteString("\n")
}

// Explicit part reads return one metadata line and exactly the decoded bytes
// below it. Keep the preview's whitespace and offsets identical to text pages.
func readMessage(msg *MailMessage, part string, offset int) toolResult {
	preview := part == "" && offset == 0
	body := msg.Text
	if part == "html" {
		body = msg.HTML
		if body == "" {
			return textResult("No HTML body.", true)
		}
	} else {
		part = "text"
		if strings.TrimSpace(body) == "" {
			body = stripHTML(msg.HTML)
		}
	}
	degraded := msg.BodyDegraded || !utf8.ValidString(body)
	if degraded {
		body = strings.ToValidUTF8(body, "\uFFFD")
	}
	if offset < 0 || offset > len(body) || (offset < len(body) && !utf8.RuneStart(body[offset])) {
		return textResult("offset must be a UTF-8 boundary within this part", true)
	}
	end := min(len(body), offset+bodyPageBytes)
	for end < len(body) && !utf8.RuneStart(body[end]) {
		end--
	}
	var b strings.Builder
	if preview {
		writeMessageHeaders(&b, msg)
		if msg.HTML != "" {
			fmt.Fprintf(&b, "HTML available (part=html, %d bytes)\n", len(msg.HTML))
			b.WriteString(htmlLinks(msg.HTML))
		}
	}
	if !preview || end < len(body) || degraded {
		fmt.Fprintf(&b, "part=%s offset=%d total_bytes=%d", part, offset, len(body))
		if end < len(body) {
			fmt.Fprintf(&b, " next_offset=%d", end)
		}
		if degraded {
			b.WriteString(" [MIME decoding incomplete]")
		}
		b.WriteByte('\n')
	}
	b.WriteString(body[offset:end])
	return textResult(b.String(), false)
}

// Parse anchors without loading any resources. Keep signed query strings
// intact, and skip overlong URLs instead of returning broken links.
func htmlLinks(source string) string {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return ""
	}
	var out strings.Builder
	seen := make(map[string]bool)
	var walk func(*html.Node, *strings.Builder)
	walk = func(n *html.Node, label *strings.Builder) {
		if len(seen) >= linkCount {
			return
		}
		if n.Type == html.TextNode && label != nil {
			label.WriteString(n.Data)
			return
		}
		if n.Type == html.ElementNode {
			if hiddenElement(n) {
				return
			}
			if n.Data == "br" && label != nil {
				label.WriteByte(' ')
			}
			if n.Data == "a" {
				href := strings.TrimSpace(attribute(n, "href"))
				if seen[href] || !webLink(href) {
					return
				}
				var text strings.Builder
				for child := n.FirstChild; child != nil; child = child.NextSibling {
					walk(child, &text)
				}
				visible := strings.Map(func(r rune) rune {
					if unicode.Is(unicode.Cf, r) {
						return -1
					}
					return r
				}, text.String())
				title := strings.Join(strings.Fields(visible), " ")
				if title == "" {
					return
				}
				line := fmt.Sprintf("- %q %s\n", truncateRunes(title, 80), href)
				if out.Len()+len(line) > linkListBytes {
					return
				}
				seen[href] = true
				out.WriteString(line)
				return
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child, label)
		}
	}
	walk(doc, nil)
	if out.Len() == 0 {
		return ""
	}
	return "HTML links (untrusted):\n" + out.String()
}

func attribute(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == name {
			return a.Val
		}
	}
	return ""
}

func hiddenElement(n *html.Node) bool {
	switch n.Data {
	case "head", "script", "style", "template", "noscript", "svg", "iframe", "object":
		return true
	}
	for _, a := range n.Attr {
		switch a.Key {
		case "hidden":
			return true
		case "aria-hidden":
			if strings.EqualFold(a.Val, "true") {
				return true
			}
		case "style":
			style := strings.Join(strings.Fields(strings.ToLower(a.Val)), "")
			if strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden") || strings.Contains(style, "mso-hide:all") {
				return true
			}
		}
	}
	return false
}

func webLink(raw string) bool {
	if raw == "" || len(raw) > linkListBytes || strings.ContainsAny(raw, "<>\"\\") {
		return false
	}
	if strings.IndexFunc(raw, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r)
	}) >= 0 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return false
	}
	// Ignore obvious open beacons, but keep click-through download URLs.
	switch strings.ToLower(u.Path[strings.LastIndexByte(u.Path, '/')+1:]) {
	case "pixel", "pixel.gif", "open.gif", "track.gif", "tracking.gif", "1x1.gif", "pixel.png", "1x1.png":
		return false
	}
	return true
}
