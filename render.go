package main

import (
	"bytes"
	"fmt"
	"html"
	"html/template"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

type TOCItem struct {
	Level int
	ID    string
	Text  string
}

type Renderer struct {
	md goldmark.Markdown
}

func newRenderer() *Renderer {
	// Intentionally omit gmhtml.WithUnsafe() so raw HTML in Markdown (including AI-generated
	// content) is never rendered directly, preventing XSS.
	md := goldmark.New(
		goldmark.WithExtensions(
			extension.GFM,
		),
		goldmark.WithParserOptions(
			parser.WithAutoHeadingID(),
		),
		goldmark.WithRendererOptions(
			gmhtml.WithHardWraps(),
		),
	)
	return &Renderer{md: md}
}

type unicodeIDs struct {
	used map[string]int
}

func newUnicodeIDs() *unicodeIDs {
	reserved := []string{
		"header", "body", "footer", "main", "secondary", "logo", "nav",
		"nav-switch", "theme-toggle", "mobile-drawer", "mobile-toc", "mobile-toc-btn", "desktop-toc",
		"search-input", "post-form", "content", "title", "slug", "tags", "summary",
		"tab-edit", "tab-preview", "preview-pane", "csrf-token", "save-status",
		"btn-save-stay", "btn-upload-image", "btn-force-overwrite", "copy-draft-btn",
		"draft-restore-bar", "btn-draft-restore", "btn-draft-discard", "image-file-input",
		"batch-form", "batch-action", "batch-clear", "batch-clear-desktop", "select-all", "select-all-mobile", "selected-count",
		"admin-upload-btn", "admin-image-input", "admin-upload-status",
		"email", "password", "current_password", "new_password", "confirm_password",
		"site_title", "site_subtitle", "home_intro", "footer_text", "favicon_url", "page_size",
	}
	used := make(map[string]int, len(reserved))
	for _, id := range reserved {
		used[id] = 1
	}
	return &unicodeIDs{used: used}
}

func (u *unicodeIDs) Generate(value []byte, kind ast.NodeKind) []byte {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.TrimSpace(string(value)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(unicode.ToLower(r))
			prevDash = false
		case r == '-' || r == '_' || unicode.IsSpace(r):
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	base := strings.Trim(b.String(), "-")
	if base == "" {
		base = "section"
	}
	return u.unique(base)
}

func (u *unicodeIDs) Put(value []byte) {
	base := string(value)
	if base != "" {
		u.used[base]++
	}
}

func (u *unicodeIDs) unique(base string) []byte {
	if base == "" {
		base = "section"
	}
	n := u.used[base]
	u.used[base] = n + 1
	if n == 0 {
		return []byte(base)
	}
	candidate := fmt.Sprintf("%s-%d", base, n)
	for u.used[candidate] > 0 {
		n++
		candidate = fmt.Sprintf("%s-%d", base, n)
	}
	u.used[candidate] = 1
	return []byte(candidate)
}

func (r *Renderer) Render(src string) (template.HTML, []TOCItem, error) {
	source := []byte(src)
	pctx := parser.NewContext(parser.WithIDs(newUnicodeIDs()))
	doc := r.md.Parser().Parse(text.NewReader(source), parser.WithContext(pctx))

	var toc []TOCItem
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		h, ok := n.(*ast.Heading)
		if !ok || h.Level < 1 || h.Level > 4 {
			return ast.WalkContinue, nil
		}
		idRaw, _ := h.AttributeString("id")
		var id string
		switch v := idRaw.(type) {
		case []byte:
			id = string(v)
		case string:
			id = v
		}
		headingText := strings.TrimSpace(extractPlainText(h, source))
		if id != "" && headingText != "" {
			toc = append(toc, TOCItem{
				Level: h.Level,
				ID:    id,
				Text:  headingText,
			})
		}
		return ast.WalkContinue, nil
	})

	var buf bytes.Buffer
	if err := r.md.Renderer().Render(&buf, source, doc); err != nil {
		return "", nil, err
	}
	rendered := replaceTableAlignStyles(buf.String())
	return template.HTML(enhanceImageFigures(rendered)), toc, nil
}

var (
	tableAlignStyleRe     = regexp.MustCompile(`<(t[hd])\s+style="text-align:(left|center|right)">`)
	standaloneImgRe       = regexp.MustCompile(`<p>(<img\b[^>]*>)</p>`)
	standaloneLinkedImgRe = regexp.MustCompile(`<p>(<a\b[^>]*><img\b[^>]*></a>)</p>`)
	imgAltAttrRe          = regexp.MustCompile(`\balt="([^"]*)"`)
	autoFilenameRe        = regexp.MustCompile(`^(?:img|dsc|pxl|mvimg|screenshot|screen_shot|snipaste|wx_camera|mmexport|pasted[_ -]?image|photo)(?:[-_ ][0-9a-z_-]+|[0-9]+)$`)
	hexOrDigitsRe         = regexp.MustCompile(`^(?:[0-9]{6,}|[0-9a-f_-]*[0-9][0-9a-f_-]{7,})$`)
)

func replaceTableAlignStyles(rendered string) string {
	return tableAlignStyleRe.ReplaceAllString(rendered, `<$1 class="ta-$2">`)
}

func isMeaningfulCaption(alt string) bool {
	s := strings.TrimSpace(alt)
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	switch low {
	case "image", "img", "photo", "picture", "screenshot", "paste", "pasted image", "untitled", "图片", "截图":
		return false
	}
	// Bare filename with image extension and no whitespace (e.g. shot.png, 微信图片_123.jpg)
	if !strings.ContainsAny(low, " \t\n") {
		for _, ext := range []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".svg", ".bmp", ".heic", ".ico"} {
			if strings.HasSuffix(low, ext) {
				return false
			}
		}
	}
	if autoFilenameRe.MatchString(low) || hexOrDigitsRe.MatchString(low) {
		return false
	}
	return true
}

func wrapStandaloneImage(inner string) string {
	var caption string
	if m := imgAltAttrRe.FindStringSubmatch(inner); len(m) == 2 {
		alt := html.UnescapeString(m[1])
		if isMeaningfulCaption(alt) {
			caption = html.EscapeString(strings.TrimSpace(alt))
		}
	}
	if caption != "" {
		return `<figure class="md-figure">` + inner + `<figcaption>` + caption + `</figcaption></figure>`
	}
	return `<figure class="md-figure">` + inner + `</figure>`
}

func enhanceImageFigures(rendered string) string {
	out := standaloneLinkedImgRe.ReplaceAllStringFunc(rendered, func(match string) string {
		sub := standaloneLinkedImgRe.FindStringSubmatch(match)
		if len(sub) != 2 {
			return match
		}
		return wrapStandaloneImage(sub[1])
	})
	out = standaloneImgRe.ReplaceAllStringFunc(out, func(match string) string {
		sub := standaloneImgRe.FindStringSubmatch(match)
		if len(sub) != 2 {
			return match
		}
		return wrapStandaloneImage(sub[1])
	})
	return out
}

func extractPlainText(n ast.Node, source []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(cur ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := cur.(type) {
		case *ast.Text:
			b.Write(v.Segment.Value(source))
		case *ast.CodeSpan:
			// CodeSpan children are Text nodes; avoid duplicating.
		case *ast.String:
			b.Write(v.Value)
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// makeSnippet extracts a rune-safe plain text excerpt around the first matching search term.
func makeSnippet(content, query string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 160
	}
	// Flatten whitespace and common markdown noise for list previews.
	clean := strings.ReplaceAll(content, "\r\n", "\n")
	clean = strings.Join(strings.Fields(clean), " ")
	runes := []rune(clean)
	if len(runes) == 0 {
		return ""
	}
	if len(runes) <= maxRunes {
		return clean
	}

	start := 0
	terms := splitSearchTerms(query)
	if len(terms) > 0 {
		lower := strings.ToLower(clean)
		if idx := strings.Index(lower, strings.ToLower(terms[0])); idx >= 0 {
			runeIdx := len([]rune(lower[:idx]))
			start = runeIdx - maxRunes/3
			if start < 0 {
				start = 0
			}
		}
	}
	end := start + maxRunes
	if end > len(runes) {
		end = len(runes)
		start = end - maxRunes
		if start < 0 {
			start = 0
		}
	}

	prefix := ""
	suffix := ""
	if start > 0 {
		prefix = "…"
	}
	if end < len(runes) {
		suffix = "…"
	}
	return prefix + string(runes[start:end]) + suffix
}

// highlightSnippetHTML escapes snippet text safely and wraps case-insensitive
// matches of query terms in <mark>...</mark>.
func highlightSnippetHTML(snippet, query string) template.HTML {
	if snippet == "" {
		return ""
	}
	terms := splitSearchTerms(query)
	if len(terms) == 0 {
		return template.HTML(html.EscapeString(snippet))
	}

	// Match on rune slices with unicode.ToLower per rune so indices align 1:1.
	orig := []rune(snippet)
	low := make([]rune, len(orig))
	for i, r := range orig {
		low[i] = unicode.ToLower(r)
	}

	termRunes := make([][]rune, 0, len(terms))
	for _, t := range terms {
		raw := []rune(t)
		tr := make([]rune, len(raw))
		for i, r := range raw {
			tr[i] = unicode.ToLower(r)
		}
		if len(tr) > 0 {
			termRunes = append(termRunes, tr)
		}
	}
	sort.Slice(termRunes, func(i, j int) bool {
		return len(termRunes[i]) > len(termRunes[j])
	})

	type span struct{ start, end int }
	var spans []span
	for i := 0; i < len(low); {
		matchedLen := 0
		for _, tr := range termRunes {
			if i+len(tr) <= len(low) && runesEqual(low[i:i+len(tr)], tr) {
				matchedLen = len(tr)
				break
			}
		}
		if matchedLen > 0 {
			spans = append(spans, span{start: i, end: i + matchedLen})
			i += matchedLen
		} else {
			i++
		}
	}
	if len(spans) == 0 {
		return template.HTML(html.EscapeString(snippet))
	}

	var b strings.Builder
	pos := 0
	for _, sp := range spans {
		if sp.start > pos {
			b.WriteString(html.EscapeString(string(orig[pos:sp.start])))
		}
		b.WriteString("<mark>")
		b.WriteString(html.EscapeString(string(orig[sp.start:sp.end])))
		b.WriteString("</mark>")
		pos = sp.end
	}
	if pos < len(orig) {
		b.WriteString(html.EscapeString(string(orig[pos:])))
	}
	return template.HTML(b.String())
}

func runesEqual(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

var inlineLinkRe = regexp.MustCompile(`\[([^\]\r\n]{1,120})\]\(([^\)\s]{1,400})\)`)

func isSafeInlineLinkURL(raw string) (string, bool) {
	u := strings.TrimSpace(raw)
	if u == "" || strings.ContainsAny(u, " \t\r\n<>\"'\\") {
		return "", false
	}
	for _, r := range u {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	if strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//") {
		return u, false
	}
	low := strings.ToLower(u)
	if strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://") {
		return u, true
	}
	if strings.HasPrefix(low, "mailto:") && len(u) > len("mailto:") {
		return u, false
	}
	return "", false
}

// renderSimpleInlineLinks safely renders plain text with optional [label](url) links.
// All raw HTML is escaped; only https://, http://, mailto:, and same-site /paths are linked.
func renderSimpleInlineLinks(text string, allowNewlines bool) template.HTML {
	s := strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if s == "" {
		return ""
	}
	escapePlain := func(part string) string {
		esc := html.EscapeString(part)
		if allowNewlines {
			esc = strings.ReplaceAll(esc, "\n", "<br>")
		}
		return esc
	}

	matches := inlineLinkRe.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return template.HTML(escapePlain(s))
	}

	var b strings.Builder
	pos := 0
	for _, m := range matches {
		if m[0] > pos {
			b.WriteString(escapePlain(s[pos:m[0]]))
		}
		label := s[m[2]:m[3]]
		rawURL := s[m[4]:m[5]]
		isImageSyntax := m[0] > 0 && s[m[0]-1] == '!'
		if !isImageSyntax {
			if safeURL, isExternal := isSafeInlineLinkURL(rawURL); safeURL != "" {
				b.WriteString(`<a href="`)
				b.WriteString(html.EscapeString(safeURL))
				b.WriteByte('"')
				if isExternal {
					b.WriteString(` target="_blank" rel="noopener noreferrer"`)
				}
				b.WriteByte('>')
				b.WriteString(html.EscapeString(label))
				b.WriteString(`</a>`)
				pos = m[1]
				continue
			}
		}
		b.WriteString(escapePlain(s[m[0]:m[1]]))
		pos = m[1]
	}
	if pos < len(s) {
		b.WriteString(escapePlain(s[pos:]))
	}
	return template.HTML(b.String())
}
