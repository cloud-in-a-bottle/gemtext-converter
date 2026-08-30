package main

import (
	"net/url"
	"strings"
	"testing"
)

func TestHTMLToGemtext(t *testing.T) {
	base, err := url.Parse("https://example.com/articles/page")
	if err != nil {
		t.Fatal(err)
	}
	input := `<article>
		<h1>A title</h1>
		<p>Hello <strong>world</strong>. Read <a href="/more">more</a>.</p>
		<ul><li>One</li><li>Two<ul><li>Nested</li></ul></li></ul>
		<blockquote><p>A quote</p></blockquote>
		<pre><code>let x = 1
print x</code></pre>
		<p><img src="image.jpg" alt="A view"></p>
	</article>`

	got, err := htmlToGemtext(input, base)
	if err != nil {
		t.Fatal(err)
	}
	want := "# A title\n\n" +
		"Hello world. Read more.\n" +
		"=> https://example.com/more more\n\n" +
		"* One\n* Two\n*   Nested\n\n" +
		"> A quote\n\n" +
		"```\nlet x = 1\nprint x\n```\n\n" +
		"=> https://example.com/articles/image.jpg Image: A view\n"
	if got != want {
		t.Fatalf("unexpected conversion:\n--- got ---\n%s--- want ---\n%s", got, want)
	}
}

func TestMarkdownToGemtext(t *testing.T) {
	input := "## Heading\n\nA [link](https://example.com) and **bold text**.\n\n1. First\n2. Second\n"
	got, err := markdownToGemtext(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "## Heading\n\nA link and bold text.\n=> https://example.com link\n\n* 1. First\n* 2. Second\n"
	if got != want {
		t.Fatalf("unexpected conversion:\n--- got ---\n%s--- want ---\n%s", got, want)
	}
}

func TestAutoDetection(t *testing.T) {
	htmlResult, err := convertText("auto", "<p>Hello</p>", nil)
	if err != nil {
		t.Fatal(err)
	}
	if htmlResult != "Hello\n" {
		t.Fatalf("HTML auto detection returned %q", htmlResult)
	}

	markdownResult, err := convertText("auto", "# Hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if markdownResult != "# Hello\n" {
		t.Fatalf("Markdown auto detection returned %q", markdownResult)
	}
}

func TestPlainTextDoesNotBecomeGemtextSyntax(t *testing.T) {
	got, err := convertText("plain", "# literal heading\n=> literal link", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := " # literal heading\n => literal link\n"
	if got != want {
		t.Fatalf("plain conversion = %q, want %q", got, want)
	}
}

func TestGemtextToHTMLEscapesContentAndUnsafeLinks(t *testing.T) {
	got := string(gemtextToHTML("# <script>alert(1)</script>\n=> javascript:alert(1) click\n"))
	if strings.Contains(got, "<script>") {
		t.Fatalf("rendered unsafe HTML: %s", got)
	}
	if strings.Contains(got, "javascript:") {
		t.Fatalf("rendered unsafe URL: %s", got)
	}
	if !strings.Contains(got, `href="#"`) {
		t.Fatalf("unsafe URL did not fall back to #: %s", got)
	}
}
