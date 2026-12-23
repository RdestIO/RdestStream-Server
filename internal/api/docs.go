package api

import (
	"bytes"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"

	"github.com/RdestIO/RdestStream-Server/docs"
)

const docsCacheControl = "public, max-age=300"

// docsStyle is the only styling of the docs page. Inline styles are allowed
// by the production CSP; inline scripts are not, so the page has none.
const docsStyle = `
:root{color-scheme:light dark;--fg:#1f2328;--bg:#ffffff;--muted:#59636e;--border:#d1d9e0;--code-bg:#f6f8fa;--link:#0969da}
@media (prefers-color-scheme:dark){:root{--fg:#e6edf3;--bg:#0d1117;--muted:#9198a1;--border:#3d444d;--code-bg:#151b23;--link:#4493f8}}
*{box-sizing:border-box}
html{-webkit-text-size-adjust:100%}
body{margin:0;background:var(--bg);color:var(--fg);font-family:system-ui,-apple-system,"Segoe UI",Roboto,"Helvetica Neue",Arial,sans-serif;font-size:16px;line-height:1.6}
main{max-width:60rem;margin:0 auto;padding:2rem 1rem 4rem}
h1,h2,h3{line-height:1.25;margin:2rem 0 1rem}
h1{font-size:2rem;margin-top:0;padding-bottom:.3em;border-bottom:1px solid var(--border)}
h2{font-size:1.5rem;padding-bottom:.3em;border-bottom:1px solid var(--border)}
h3{font-size:1.25rem}
a{color:var(--link);text-decoration:none}
a:hover{text-decoration:underline}
code{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,"Liberation Mono",monospace;font-size:.875em;background:var(--code-bg);padding:.15em .35em;border-radius:4px}
pre{background:var(--code-bg);border:1px solid var(--border);border-radius:6px;padding:1rem;overflow-x:auto;line-height:1.45}
pre code{background:none;padding:0;font-size:.85em}
table{border-collapse:collapse;display:block;overflow-x:auto;margin:1rem 0}
th,td{border:1px solid var(--border);padding:.4rem .75rem;text-align:left;vertical-align:top}
th{background:var(--code-bg)}
blockquote{margin:1rem 0;padding:0 1rem;color:var(--muted);border-left:4px solid var(--border)}
hr{border:0;border-top:1px solid var(--border);margin:2rem 0}
img{max-width:100%}
`

// renderDocsPage converts Markdown into a standalone HTML page. Raw HTML in
// the source is not passed through (no html.WithUnsafe).
func renderDocsPage(md []byte) ([]byte, error) {
	gm := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	)
	ctx := parser.NewContext(parser.WithIDs(newGitHubIDs()))
	doc := gm.Parser().Parse(text.NewReader(md), parser.WithContext(ctx))

	var body bytes.Buffer
	if err := gm.Renderer().Render(&body, md, doc); err != nil {
		return nil, err
	}

	title := firstH1Text(doc, md)
	if title == "" {
		title = "RdestStream"
	}

	var page bytes.Buffer
	page.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n")
	page.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	fmt.Fprintf(&page, "<title>%s</title>\n", html.EscapeString(title))
	page.WriteString("<style>" + docsStyle + "</style>\n</head>\n<body>\n<main>\n")
	page.Write(body.Bytes())
	page.WriteString("</main>\n</body>\n</html>\n")
	return page.Bytes(), nil
}

// firstH1Text returns the plain text of the first level-1 heading.
func firstH1Text(doc ast.Node, src []byte) string {
	var title string
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if h, ok := n.(*ast.Heading); ok && h.Level == 1 {
			var b bytes.Buffer
			collectText(h, src, &b)
			title = b.String()
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return title
}

func collectText(n ast.Node, src []byte, b *bytes.Buffer) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *ast.Text:
			b.Write(t.Segment.Value(src))
			if t.SoftLineBreak() || t.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(t.Value)
		default:
			collectText(c, src, b)
		}
	}
}

// mustRenderIntegrationDoc renders the compiled-in integration guide. The
// Markdown is embedded at build time, so a failure is a build defect.
func mustRenderIntegrationDoc() []byte {
	page, err := renderDocsPage(docs.Integration())
	if err != nil {
		panic(fmt.Sprintf("api: render embedded docs/integration.md: %v", err))
	}
	return page
}

// handleDocsIntegration serves the pre-rendered integration guide (public).
func (s *server) handleDocsIntegration(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", docsCacheControl)
	_, _ = w.Write(s.docsIntegrationHTML)
}

// handleDocsIntegrationMarkdown serves the raw Markdown source (public).
func (s *server) handleDocsIntegrationMarkdown(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", docsCacheControl)
	_, _ = w.Write(docs.Integration())
}

// gitHubIDs is a parser.IDs that generates heading anchors the way GitHub
// does, so GitHub-style internal links (e.g. #handling-401-invalid_token)
// resolve on the served page. goldmark's default generator drops all
// non-ASCII bytes, which breaks anchors of headings with non-ASCII letters.
type gitHubIDs struct {
	used map[string]bool
}

func newGitHubIDs() *gitHubIDs {
	return &gitHubIDs{used: map[string]bool{}}
}

// Generate lowercases the text, drops every rune that is not a letter,
// digit, space, hyphen or underscore, turns spaces into hyphens (runs of
// hyphens are kept, as on GitHub) and de-duplicates with -1, -2, ...
func (g *gitHubIDs) Generate(value []byte, kind ast.NodeKind) []byte {
	var b strings.Builder
	for _, r := range strings.ToLower(string(value)) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	base := b.String()
	if base == "" {
		if kind == ast.KindHeading {
			base = "heading"
		} else {
			base = "id"
		}
	}
	id := base
	for i := 1; g.used[id]; i++ {
		id = base + "-" + strconv.Itoa(i)
	}
	g.used[id] = true
	return []byte(id)
}

// Put marks an id (e.g. an explicit {#id} attribute) as used.
func (g *gitHubIDs) Put(value []byte) {
	g.used[string(value)] = true
}
