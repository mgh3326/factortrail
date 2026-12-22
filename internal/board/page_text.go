package board

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// readablePages is the closed list of board pages PageReader renders: GET read
// pages only. Every confirm page, the /events stream, the /live-rsi fragments,
// the POST routes and the assets are absent, so they are refused before any
// handler runs.
var readablePages = map[string]bool{
	"/": true, "/symbol": true, "/symbol/search": true, "/movers": true,
	"/strategies": true, "/orders": true, "/collection-status": true, "/kr-analysis": true,
	"/order-approvals": true, "/order-approvals/proposal": true,
	"/order-requests/plans": true, "/latest-status": true, "/run-notice": true, "/review-candidates": true,
}

// ReadablePages returns the allowlisted paths, for the tool description.
func ReadablePages() []string {
	return []string{
		"/", "/symbol", "/symbol/search", "/movers", "/strategies", "/orders",
		"/collection-status", "/kr-analysis", "/order-approvals", "/order-approvals/proposal",
		"/order-requests/plans", "/latest-status", "/run-notice", "/review-candidates",
	}
}

// ErrPageNotReadable means the path is not on the allowlist. No handler ran.
var ErrPageNotReadable = errors.New("board page is not readable through this tool")

const (
	// DefaultPageTextLimit bounds the text of one page in bytes.
	DefaultPageTextLimit = 80_000
	// maxPageHTML bounds the HTML read from a handler before conversion.
	maxPageHTML = 8 << 20
	// TruncatedMarker ends a page whose text was cut at the limit.
	TruncatedMarker = "[truncated: the page text exceeded the size limit; narrow it with query parameters]"
)

// Page is one rendered board page.
type Page struct {
	Status    int
	Text      string
	Truncated bool
}

// PageReader renders allowlisted board pages to text by calling the board
// handler in process: no network hop and no credential of its own. The caller
// authenticates the request; the context it passes carries the identity.
type PageReader struct {
	handler http.Handler
	limit   int
}

// NewPageReader reads pages from handler, the un-gated board handler.
func NewPageReader(handler http.Handler) *PageReader {
	return &PageReader{handler: handler, limit: DefaultPageTextLimit}
}

// Read renders one page. rawQuery is passed through as given.
func (p *PageReader) Read(ctx context.Context, path, rawQuery string) (Page, error) {
	if !readablePages[path] {
		return Page{}, ErrPageNotReadable
	}
	rawQuery = strings.TrimPrefix(rawQuery, "?")
	if _, err := url.ParseQuery(rawQuery); err != nil {
		return Page{}, errors.New("query is not a valid query string")
	}
	// This reader runs no scripts, so it takes the page whole.
	req, err := http.NewRequestWithContext(wholePage(ctx), http.MethodGet, "http://board.invalid"+path, nil)
	if err != nil {
		return Page{}, err
	}
	req.URL.RawQuery = rawQuery
	req.RequestURI = req.URL.RequestURI()
	req.Host = "board.invalid"
	w := &pageWriter{header: http.Header{}, status: http.StatusOK}
	p.handler.ServeHTTP(w, req)

	page := Page{Status: w.status}
	if loc := w.header.Get("Location"); loc != "" && w.status >= 300 && w.status < 400 {
		page.Text = "redirect (" + http.StatusText(w.status) + "): " + safeHref(loc) + "\n"
		return page, nil
	}
	text := pageText(bytes.NewReader(w.body.Bytes()), w.header.Get("Content-Type"))
	if w.over {
		text += "\n" + TruncatedMarker + "\n"
		page.Truncated = true
	}
	page.Text, page.Truncated = capText(text, p.limit, page.Truncated)
	return page, nil
}

// capText cuts text to limit bytes on a rune boundary and ends it with the
// marker when anything was cut.
func capText(text string, limit int, already bool) (string, bool) {
	if len(text) <= limit {
		return text, already
	}
	marker := "\n" + TruncatedMarker + "\n"
	text = strings.TrimSuffix(text, marker)
	if len(text) <= limit {
		return text + marker, true
	}
	cut := limit
	for cut > 0 && cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + marker, true
}

// pageWriter buffers a handler's answer in memory, capped.
type pageWriter struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
	over   bool
}

func (w *pageWriter) Header() http.Header { return w.header }

func (w *pageWriter) WriteHeader(status int) {
	if !w.wrote {
		w.status, w.wrote = status, true
	}
}

func (w *pageWriter) Write(b []byte) (int, error) {
	w.wrote = true
	if room := maxPageHTML - w.body.Len(); len(b) > room {
		w.body.Write(b[:room])
		w.over = true
		return len(b), nil
	}
	return w.body.Write(b)
}

// pageText turns the handler's body into readable text. Anything that is not
// HTML is returned as plain text.
func pageText(r io.Reader, contentType string) string {
	if !strings.HasPrefix(contentType, "text/html") {
		b, _ := io.ReadAll(r)
		return string(b)
	}
	root, err := html.Parse(r)
	if err != nil {
		return ""
	}
	t := &textWriter{}
	t.walk(root)
	return t.String()
}

// droppedElements never reach the output with any of their contents: forms,
// buttons and inputs carry the nonces, approval hashes and confirmation
// tokens, and scripts and styles are not page text.
var droppedElements = map[atom.Atom]bool{
	atom.Form: true, atom.Button: true, atom.Input: true, atom.Select: true,
	atom.Textarea: true, atom.Option: true, atom.Optgroup: true, atom.Datalist: true,
	atom.Script: true, atom.Style: true, atom.Template: true, atom.Noscript: true,
	atom.Iframe: true, atom.Object: true, atom.Embed: true, atom.Meta: true,
	atom.Link: true, atom.Base: true,
}

var blockElements = map[atom.Atom]bool{
	atom.Address: true, atom.Article: true, atom.Aside: true, atom.Blockquote: true,
	atom.Body: true, atom.Details: true, atom.Dd: true, atom.Div: true, atom.Dl: true,
	atom.Dt: true, atom.Fieldset: true, atom.Figcaption: true, atom.Figure: true,
	atom.Footer: true, atom.Header: true, atom.Hr: true, atom.Main: true,
	atom.Nav: true, atom.P: true, atom.Pre: true, atom.Section: true,
	atom.Summary: true, atom.Ul: true, atom.Ol: true, atom.Table: true,
	atom.Caption: true, atom.Thead: true, atom.Tbody: true, atom.Tfoot: true,
}

type textWriter struct {
	buf     strings.Builder
	line    strings.Builder // the line being built
	noSpace bool
	cells   int
	inRow   bool
}

func (t *textWriter) String() string {
	t.flush()
	return strings.TrimSpace(t.buf.String()) + "\n"
}

func (t *textWriter) flush() {
	line := strings.TrimSpace(t.line.String())
	t.line.Reset()
	t.noSpace = false
	if line != "" {
		t.buf.WriteString(line)
		t.buf.WriteByte('\n')
	}
}

// text appends the words of one text node. Separate text nodes are kept apart
// by one space, so a cell holding "10주<span>1,000원</span>" keeps both values
// readable; a prefix such as "# " or " | " is not followed by an extra space.
func (t *textWriter) text(s string) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return
	}
	if t.line.Len() > 0 && !t.noSpace {
		t.line.WriteByte(' ')
	}
	t.line.WriteString(strings.Join(fields, " "))
	t.noSpace = false
}

// prefix appends a structural token that the next words follow directly.
func (t *textWriter) prefix(s string) {
	t.line.WriteString(s)
	t.noSpace = true
}

func (t *textWriter) walk(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		t.text(n.Data)
		return
	case html.ElementNode:
		if droppedElements[n.DataAtom] {
			return
		}
		if n.DataAtom == atom.Head {
			t.title(n)
			return
		}
		t.element(n)
		return
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		t.walk(c)
	}
}

func (t *textWriter) title(head *html.Node) {
	for c := head.FirstChild; c != nil; c = c.NextSibling {
		if c.DataAtom == atom.Title && c.FirstChild != nil {
			t.text("Title: " + c.FirstChild.Data)
			t.flush()
		}
	}
}

func (t *textWriter) children(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		t.walk(c)
	}
}

func (t *textWriter) element(n *html.Node) {
	switch n.DataAtom {
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		t.flush()
		t.prefix(strings.Repeat("#", int(n.Data[1]-'0')) + " ")
		t.children(n)
		t.flush()
	case atom.Li:
		t.flush()
		t.prefix("- ")
		t.children(n)
		t.flush()
	case atom.Br:
		t.flush()
	case atom.Tr:
		t.flush()
		t.cells = 0
		t.inRow = true
		t.children(n)
		t.inRow = false
		t.flush()
	case atom.Th, atom.Td:
		if t.inRow && t.cells > 0 {
			t.prefix(" | ")
		}
		t.cells++
		t.children(n)
	case atom.A:
		t.link(n)
	default:
		block := blockElements[n.DataAtom]
		if block {
			t.flush()
		}
		t.children(n)
		if block {
			t.flush()
		}
	}
}

// link writes the link text and, when the target is safe to show, the target
// in parentheses.
func (t *textWriter) link(n *html.Node) {
	t.children(n)
	href := ""
	for _, a := range n.Attr {
		if a.Key == "href" {
			href = safeHref(a.Val)
		}
	}
	if href != "" {
		t.line.WriteString(" (" + href + ")")
		t.noSpace = false
	}
}

// sensitiveKeyParts name query parameters that carry a secret. A link that
// holds one keeps its path and its other parameters but never the value.
var sensitiveKeyParts = []string{"nonce", "hash", "token", "secret", "csrf", "sig", "key", "password", "code_sha", "otp"}

// safeHref returns the link target without any secret-bearing parameter, or ""
// when the target is not a plain board link: a script or data URL, or a
// confirm page, which exists only to carry a decision.
func safeHref(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "#") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	if u.User != nil {
		return ""
	}
	if strings.HasSuffix(strings.TrimSuffix(u.Path, "/"), "/confirm") {
		return ""
	}
	q := u.Query()
	for key := range q {
		lower := strings.ToLower(key)
		for _, part := range sensitiveKeyParts {
			if strings.Contains(lower, part) {
				q.Del(key)
				break
			}
		}
	}
	u.RawQuery = q.Encode()
	u.Fragment = ""
	return u.String()
}
