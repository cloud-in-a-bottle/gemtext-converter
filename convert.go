package main

import (
	"bytes"
	"fmt"
	stdhtml "html"
	"html/template"
	"net/url"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/renderer/html"
	xhtml "golang.org/x/net/html"
)

type gemLink struct {
	URL   string
	Label string
}

type gemRenderer struct {
	base *url.URL
	out  strings.Builder
}

func convertText(format, input string, base *url.URL) (string, error) {
	switch format {
	case "auto":
		if looksLikeHTML(input) {
			return htmlToGemtext(input, base)
		}
		return markdownToGemtext(input, base)
	case "html":
		return htmlToGemtext(input, base)
	case "markdown":
		return markdownToGemtext(input, base)
	case "plain":
		input = strings.ReplaceAll(input, "\r\n", "\n")
		input = strings.ReplaceAll(input, "\r", "\n")
		if strings.TrimSpace(input) == "" {
			return "", nil
		}
		var lines []string
		for _, line := range strings.Split(strings.TrimSpace(input), "\n") {
			lines = append(lines, plainGemtextLine(line))
		}
		return strings.Join(lines, "\n") + "\n", nil
	default:
		return "", fmt.Errorf("unknown format %q", format)
	}
}

func looksLikeHTML(input string) bool {
	lower := strings.ToLower(input)
	for _, tag := range []string{"<!doctype", "<html", "<body", "<article", "<main", "<section", "<div", "<p", "<h1", "<h2", "<ul", "<ol", "<blockquote", "<pre"} {
		if strings.Contains(lower, tag) {
			return true
		}
	}
	return false
}

func markdownToGemtext(input string, base *url.URL) (string, error) {
	md := goldmark.New(goldmark.WithRendererOptions(html.WithUnsafe()))
	var rendered bytes.Buffer
	if err := md.Convert([]byte(input), &rendered); err != nil {
		return "", err
	}
	return htmlToGemtext(rendered.String(), base)
}

func htmlToGemtext(input string, base *url.URL) (string, error) {
	doc, err := xhtml.Parse(strings.NewReader(input))
	if err != nil {
		return "", err
	}
	r := &gemRenderer{base: base}
	r.renderChildren(doc)
	result := strings.TrimSpace(r.out.String())
	if result == "" {
		return "", nil
	}
	return result + "\n", nil
}

func (r *gemRenderer) renderChildren(parent *xhtml.Node) {
	for node := parent.FirstChild; node != nil; {
		if isBlock(node) {
			r.renderBlock(node)
			node = node.NextSibling
			continue
		}

		var raw strings.Builder
		var links []gemLink
		for node != nil && !isBlock(node) {
			r.renderInline(node, &raw, &links)
			node = node.NextSibling
		}
		r.writeParagraph(cleanInline(raw.String()), links)
	}
}

func (r *gemRenderer) renderBlock(node *xhtml.Node) {
	if node.Type != xhtml.ElementNode {
		r.renderChildren(node)
		return
	}

	tag := strings.ToLower(node.Data)
	switch tag {
	case "script", "style", "noscript", "svg", "nav", "form", "button":
		return
	case "h1", "h2", "h3", "h4", "h5", "h6":
		var raw strings.Builder
		var links []gemLink
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			r.renderInline(child, &raw, &links)
		}
		level := int(tag[1] - '0')
		if level > 3 {
			level = 3
		}
		if text := cleanInline(raw.String()); text != "" {
			r.writeLine(strings.Repeat("#", level) + " " + text)
			r.writeLinks(links)
			r.writeBlank()
		}
	case "p", "address", "figcaption", "dt", "dd":
		var raw strings.Builder
		var links []gemLink
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			r.renderInline(child, &raw, &links)
		}
		r.writeParagraph(cleanInline(raw.String()), links)
	case "ul", "ol":
		r.renderList(node, 0)
		r.writeBlank()
	case "blockquote":
		quoted := &gemRenderer{base: r.base}
		quoted.renderChildren(node)
		for _, line := range strings.Split(strings.TrimSpace(quoted.out.String()), "\n") {
			if strings.TrimSpace(line) == "" {
				r.writeLine(">")
			} else {
				r.writeLine("> " + line)
			}
		}
		r.writeBlank()
	case "pre":
		text := strings.Trim(textContent(node), "\n")
		if text != "" {
			r.writeLine("```")
			r.out.WriteString(text)
			r.out.WriteByte('\n')
			r.writeLine("```")
			r.writeBlank()
		}
	case "table":
		r.renderTable(node)
	case "hr":
		r.writeLine("---")
		r.writeBlank()
	default:
		r.renderChildren(node)
	}
}

func (r *gemRenderer) renderList(list *xhtml.Node, depth int) {
	ordered := strings.EqualFold(list.Data, "ol")
	number := 1
	for item := list.FirstChild; item != nil; item = item.NextSibling {
		if item.Type != xhtml.ElementNode || !strings.EqualFold(item.Data, "li") {
			continue
		}
		var raw strings.Builder
		var links []gemLink
		for child := item.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == xhtml.ElementNode && (strings.EqualFold(child.Data, "ul") || strings.EqualFold(child.Data, "ol")) {
				continue
			}
			r.renderInline(child, &raw, &links)
		}
		text := cleanInline(raw.String())
		if ordered {
			text = fmt.Sprintf("%d. %s", number, text)
		}
		if text != "" {
			r.writeLine("* " + strings.Repeat("  ", depth) + text)
		}
		r.writeLinks(links)
		for child := item.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == xhtml.ElementNode && (strings.EqualFold(child.Data, "ul") || strings.EqualFold(child.Data, "ol")) {
				r.renderList(child, depth+1)
			}
		}
		number++
	}
}

func (r *gemRenderer) renderTable(table *xhtml.Node) {
	var rows []string
	var links []gemLink
	var visit func(*xhtml.Node)
	visit = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode && strings.EqualFold(node.Data, "tr") {
			var cells []string
			for cell := node.FirstChild; cell != nil; cell = cell.NextSibling {
				if cell.Type != xhtml.ElementNode || (!strings.EqualFold(cell.Data, "th") && !strings.EqualFold(cell.Data, "td")) {
					continue
				}
				var raw strings.Builder
				for child := cell.FirstChild; child != nil; child = child.NextSibling {
					r.renderInline(child, &raw, &links)
				}
				cells = append(cells, cleanInline(raw.String()))
			}
			if len(cells) > 0 {
				rows = append(rows, strings.Join(cells, " | "))
			}
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(table)
	if len(rows) == 0 {
		return
	}
	r.writeLine("```table")
	for _, row := range rows {
		r.writeLine(row)
	}
	r.writeLine("```")
	r.writeLinks(links)
	r.writeBlank()
}

func (r *gemRenderer) renderInline(node *xhtml.Node, raw *strings.Builder, links *[]gemLink) {
	if node.Type == xhtml.TextNode {
		raw.WriteString(node.Data)
		return
	}
	if node.Type != xhtml.ElementNode {
		return
	}

	tag := strings.ToLower(node.Data)
	switch tag {
	case "script", "style", "noscript", "svg", "nav", "form", "button", "ul", "ol", "table":
		return
	case "br":
		raw.WriteByte('\n')
		return
	case "img":
		href := resolveURL(attr(node, "src"), r.base)
		if href != "" {
			label := strings.TrimSpace(attr(node, "alt"))
			if label == "" {
				label = "Image"
			} else {
				label = "Image: " + label
			}
			*links = append(*links, gemLink{URL: href, Label: label})
		}
		return
	case "a":
		var labelRaw strings.Builder
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			r.renderInline(child, &labelRaw, links)
		}
		label := cleanInline(labelRaw.String())
		href := resolveURL(attr(node, "href"), r.base)
		if label == "" {
			label = href
		}
		raw.WriteString(label)
		if href != "" {
			*links = append(*links, gemLink{URL: href, Label: label})
		}
		return
	}

	for child := node.FirstChild; child != nil; child = child.NextSibling {
		r.renderInline(child, raw, links)
	}
}

func (r *gemRenderer) writeParagraph(text string, links []gemLink) {
	if text != "" {
		for _, line := range strings.Split(text, "\n") {
			r.writeLine(plainGemtextLine(line))
		}
	}
	r.writeLinks(links)
	if text != "" || len(links) > 0 {
		r.writeBlank()
	}
}

func plainGemtextLine(line string) string {
	if strings.HasPrefix(line, "# ") || strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### ") ||
		strings.HasPrefix(line, "=>") || strings.HasPrefix(line, "* ") || strings.HasPrefix(line, ">") ||
		strings.HasPrefix(line, "```") {
		return " " + line
	}
	return line
}

func (r *gemRenderer) writeLinks(links []gemLink) {
	seen := make(map[string]bool)
	for _, link := range links {
		key := link.URL + "\x00" + link.Label
		if link.URL == "" || seen[key] {
			continue
		}
		seen[key] = true
		line := "=> " + link.URL
		if link.Label != "" && link.Label != link.URL {
			line += " " + strings.ReplaceAll(link.Label, "\n", " ")
		}
		r.writeLine(line)
	}
}

func (r *gemRenderer) writeLine(line string) {
	r.out.WriteString(strings.TrimRight(line, " \t"))
	r.out.WriteByte('\n')
}

func (r *gemRenderer) writeBlank() {
	if r.out.Len() == 0 {
		return
	}
	value := r.out.String()
	if strings.HasSuffix(value, "\n\n") {
		return
	}
	if !strings.HasSuffix(value, "\n") {
		r.out.WriteByte('\n')
	}
	r.out.WriteByte('\n')
}

func isBlock(node *xhtml.Node) bool {
	if node.Type != xhtml.ElementNode {
		return false
	}
	switch strings.ToLower(node.Data) {
	case "html", "body", "main", "article", "section", "header", "footer", "aside", "div",
		"h1", "h2", "h3", "h4", "h5", "h6", "p", "address", "figcaption", "dt", "dd",
		"ul", "ol", "blockquote", "pre", "table", "hr", "figure", "details":
		return true
	default:
		return false
	}
}

func cleanInline(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	var lines []string
	for _, line := range strings.Split(value, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func textContent(node *xhtml.Node) string {
	var out strings.Builder
	var visit func(*xhtml.Node)
	visit = func(current *xhtml.Node) {
		if current.Type == xhtml.TextNode {
			out.WriteString(current.Data)
			return
		}
		for child := current.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(node)
	return out.String()
}

func attr(node *xhtml.Node, name string) string {
	for _, attribute := range node.Attr {
		if strings.EqualFold(attribute.Key, name) {
			return strings.TrimSpace(attribute.Val)
		}
	}
	return ""
}

func resolveURL(raw string, base *url.URL) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if base != nil {
		parsed = base.ResolveReference(parsed)
	}
	return parsed.String()
}

func gemtextToHTML(input string) template.HTML {
	var out strings.Builder
	inPre := false
	inList := false
	closeList := func() {
		if inList {
			out.WriteString("</ul>\n")
			inList = false
		}
	}

	for _, line := range strings.Split(strings.ReplaceAll(input, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "```") {
			closeList()
			if inPre {
				out.WriteString("</code></pre>\n")
			} else {
				out.WriteString("<pre><code>")
			}
			inPre = !inPre
			continue
		}
		if inPre {
			out.WriteString(stdhtml.EscapeString(line))
			out.WriteByte('\n')
			continue
		}

		switch {
		case strings.HasPrefix(line, "### "):
			closeList()
			fmt.Fprintf(&out, "<h3>%s</h3>\n", stdhtml.EscapeString(strings.TrimPrefix(line, "### ")))
		case strings.HasPrefix(line, "## "):
			closeList()
			fmt.Fprintf(&out, "<h2>%s</h2>\n", stdhtml.EscapeString(strings.TrimPrefix(line, "## ")))
		case strings.HasPrefix(line, "# "):
			closeList()
			fmt.Fprintf(&out, "<h1>%s</h1>\n", stdhtml.EscapeString(strings.TrimPrefix(line, "# ")))
		case strings.HasPrefix(line, "=>"):
			closeList()
			fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(line, "=>")))
			if len(fields) == 0 {
				continue
			}
			href := safeHref(fields[0])
			label := fields[0]
			if len(fields) > 1 {
				label = strings.Join(fields[1:], " ")
			}
			fmt.Fprintf(&out, "<p class=\"link\"><a href=\"%s\">%s</a></p>\n", stdhtml.EscapeString(href), stdhtml.EscapeString(label))
		case strings.HasPrefix(line, "* "):
			if !inList {
				out.WriteString("<ul>\n")
				inList = true
			}
			fmt.Fprintf(&out, "<li>%s</li>\n", stdhtml.EscapeString(strings.TrimPrefix(line, "* ")))
		case strings.HasPrefix(line, ">"):
			closeList()
			fmt.Fprintf(&out, "<blockquote>%s</blockquote>\n", stdhtml.EscapeString(strings.TrimSpace(strings.TrimPrefix(line, ">"))))
		case strings.TrimSpace(line) == "":
			closeList()
		default:
			closeList()
			fmt.Fprintf(&out, "<p>%s</p>\n", stdhtml.EscapeString(line))
		}
	}
	closeList()
	if inPre {
		out.WriteString("</code></pre>\n")
	}
	return template.HTML(out.String()) // All text and URLs are escaped above.
}

func safeHref(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "#"
	}
	switch strings.ToLower(parsed.Scheme) {
	case "", "http", "https", "gemini", "mailto":
		return parsed.String()
	default:
		return "#"
	}
}
