package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

// A read-only Notion client: search the pages shared with the user's integration and read one as text.
// Adapted from the notion extension; this extension never writes to Notion.

const notionAPI = "https://api.notion.com/v1"
const notionVersion = "2022-06-28"

var (
	errNotionToken = errors.New("Notion 不认这个 integration secret，或这页没有分享给它")
	errNotionDown  = errors.New("暂时连不上 Notion，稍后再试")
	errNotionGone  = errors.New("Notion 里找不到这一页")
	errNotionLimit = errors.New("Notion 限流了，稍后再试")
)

type notionClient struct {
	base, token string
	http        *http.Client
}

func newHTTPTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConns:          10,
		MaxIdleConnsPerHost:   4,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validHeaderSecret(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r == '\r' || r == '\n' || r == 0 || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validHTTPBase(raw string, requireHTTPSRemote bool) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	switch u.Scheme {
	case "https":
		return raw
	case "http":
		if requireHTTPSRemote && !isLoopbackHost(u.Hostname()) {
			return ""
		}
		return raw
	default:
		return ""
	}
}

func newNotion(base, token string) *notionClient {
	cleanBase := validHTTPBase(base, true)
	cleanToken := strings.TrimSpace(token)
	if !validHeaderSecret(cleanToken) {
		cleanToken = ""
	}
	return &notionClient{base: cleanBase, token: cleanToken, http: &http.Client{
		Timeout:       20 * time.Second,
		Transport:     newHTTPTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *notionClient) ready() bool { return c != nil && c.base != "" && c.token != "" }

func (c *notionClient) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.ready() {
		return errors.New("还没填 Notion integration secret")
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return errNotionDown
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Notion-Version", notionVersion)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errNotionDown
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil || len(data) > 4<<20 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errNotionDown
	}
	switch res.StatusCode {
	case http.StatusOK:
		if out != nil && json.Unmarshal(data, out) != nil {
			return errors.New("Notion 返回的内容读不懂")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errNotionToken
	case http.StatusNotFound:
		return errNotionGone
	case http.StatusTooManyRequests:
		return errNotionLimit
	}
	return fmt.Errorf("Notion 返回了 HTTP %d", res.StatusCode)
}

type notionPage struct {
	ID             string                     `json:"id"`
	URL            string                     `json:"url"`
	LastEditedTime string                     `json:"last_edited_time"`
	Properties     map[string]json.RawMessage `json:"properties"`
}

type notionList[T any] struct {
	Results    []T     `json:"results"`
	HasMore    bool    `json:"has_more"`
	NextCursor *string `json:"next_cursor"`
}

type richText struct {
	PlainText string `json:"plain_text"`
}

type richBlock struct {
	RichText []richText `json:"rich_text"`
	Title    []richText `json:"title"`
}

type notionBlock struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	HasChildren bool      `json:"has_children"`
	Paragraph   richBlock `json:"paragraph"`
	Heading1    richBlock `json:"heading_1"`
	Heading2    richBlock `json:"heading_2"`
	Heading3    richBlock `json:"heading_3"`
	Bulleted    richBlock `json:"bulleted_list_item"`
	Numbered    richBlock `json:"numbered_list_item"`
	Todo        richBlock `json:"to_do"`
	Quote       richBlock `json:"quote"`
	Callout     richBlock `json:"callout"`
	Toggle      richBlock `json:"toggle"`
	Code        richBlock `json:"code"`
}

func (c *notionClient) search(ctx context.Context, query string) ([]notionPage, error) {
	in := map[string]any{"filter": map[string]string{"property": "object", "value": "page"}, "page_size": 30,
		"sort": map[string]string{"direction": "descending", "timestamp": "last_edited_time"}}
	if query = strings.TrimSpace(query); query != "" {
		in["query"] = clip(query, 200)
	}
	var out notionList[notionPage]
	err := c.do(ctx, http.MethodPost, "/search", nil, in, &out)
	return out.Results, err
}

func (c *notionClient) page(ctx context.Context, id string) (notionPage, error) {
	var out notionPage
	err := c.do(ctx, http.MethodGet, "/pages/"+url.PathEscape(id), nil, nil, &out)
	return out, err
}

// notionDoc is a page read as text, plus the cards its toggle blocks spell out (the toggle's text is the question,
// what is folded inside it the answer).
type notionDoc struct {
	Title, URL string
	Text       string
	Toggles    []cardText
}

func (c *notionClient) read(ctx context.Context, id string) (notionDoc, error) {
	if err := ctx.Err(); err != nil {
		return notionDoc{}, err
	}
	if err := validNotionID(id); err != nil {
		return notionDoc{}, err
	}
	p, err := c.page(ctx, id)
	if err != nil {
		return notionDoc{}, err
	}
	doc := notionDoc{Title: pageTitle(p), URL: p.URL}
	var b strings.Builder
	budget := 40 // block-list requests per page read
	totalLen := 0
	if err := c.walk(ctx, id, 0, 0, &b, &doc.Toggles, &budget, &totalLen); err != nil {
		return notionDoc{}, err
	}
	doc.Text = b.String()
	return doc, nil
}

func (c *notionClient) walk(ctx context.Context, id string, depth, indent int, b *strings.Builder, toggles *[]cardText, budget, totalLen *int) error {
	if err := validNotionID(id); err != nil {
		return nil
	}
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if *budget <= 0 || *totalLen > 4*maxMaterial {
			return nil
		}
		*budget--
		q := url.Values{"page_size": {"100"}}
		if cursor != "" {
			q.Set("start_cursor", cursor)
		}
		var page notionList[notionBlock]
		if err := c.do(ctx, http.MethodGet, "/blocks/"+url.PathEscape(id)+"/children", q, nil, &page); err != nil {
			return err
		}
		for _, blk := range page.Results {
			if err := ctx.Err(); err != nil {
				return err
			}
			if *totalLen > 4*maxMaterial {
				return nil
			}
			line := notionText(blk)
			if line != "" {
				entry := strings.Repeat("  ", indent) + line + "\n"
				b.WriteString(entry)
				*totalLen += len(entry)
			}
			if !blk.HasChildren || depth >= 3 || validNotionID(blk.ID) != nil {
				continue
			}
			if blk.Type == "toggle" {
				var inner strings.Builder
				if err := c.walk(ctx, blk.ID, depth+1, 0, &inner, toggles, budget, totalLen); err != nil {
					return err
				}
				if q, a := strings.TrimSpace(plain(blk.Toggle.RichText)), strings.TrimSpace(inner.String()); q != "" && a != "" {
					*toggles = append(*toggles, cardText{Front: q, Back: a})
				}
				if inner.Len() > 0 {
					for _, l := range strings.Split(strings.TrimRight(inner.String(), "\n"), "\n") {
						b.WriteString(strings.Repeat("  ", indent+1) + l + "\n")
					}
				}
				continue
			}
			if err := c.walk(ctx, blk.ID, depth+1, indent+1, b, toggles, budget, totalLen); err != nil {
				return err
			}
		}
		if !page.HasMore || page.NextCursor == nil || *page.NextCursor == "" || *page.NextCursor == cursor {
			return nil
		}
		cursor = *page.NextCursor
	}
}

func notionText(b notionBlock) string {
	switch b.Type {
	case "paragraph":
		return plain(b.Paragraph.RichText)
	case "heading_1":
		return "# " + plain(b.Heading1.RichText)
	case "heading_2":
		return "## " + plain(b.Heading2.RichText)
	case "heading_3":
		return "### " + plain(b.Heading3.RichText)
	case "bulleted_list_item":
		return "- " + plain(b.Bulleted.RichText)
	case "numbered_list_item":
		return "1. " + plain(b.Numbered.RichText)
	case "to_do":
		return "- " + plain(b.Todo.RichText)
	case "quote":
		return "> " + plain(b.Quote.RichText)
	case "callout":
		return plain(b.Callout.RichText)
	case "toggle":
		return plain(b.Toggle.RichText)
	case "code":
		return plain(b.Code.RichText)
	}
	return ""
}

func plain(parts []richText) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.PlainText)
	}
	return b.String()
}

func pageTitle(p notionPage) string {
	for _, raw := range p.Properties {
		var prop struct {
			Type  string     `json:"type"`
			Title []richText `json:"title"`
		}
		if json.Unmarshal(raw, &prop) == nil && (prop.Type == "title" || prop.Type == "" && len(prop.Title) > 0) {
			if t := strings.TrimSpace(plain(prop.Title)); t != "" {
				return t
			}
		}
	}
	return "无标题"
}

func validNotionID(id string) error {
	if len(id) == 0 || len(id) > 128 || id == "." || id == ".." || strings.TrimSpace(id) != id {
		return errors.New("Notion 页面 ID 不对")
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) || strings.ContainsRune(`/\?#%`, r) {
			return errors.New("Notion 页面 ID 不对")
		}
	}
	return nil
}
