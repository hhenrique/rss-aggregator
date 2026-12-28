package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

const (
	maxArticlePage  = 8 << 20
	maxArticleWords = 8000 // keeps the cost of a summary in check
	minArticleWords = 80   // less is a teaser, or a page that needs JavaScript
)

// Article downloads a web page and returns the text of its article.
func Article(ctx context.Context, pageURL string) (string, error) {
	page, _, err := getLimited(ctx, pageURL, maxArticlePage)
	if err != nil {
		return "", err
	}
	if t := http.DetectContentType(page); !strings.HasPrefix(t, "text/") {
		return "", fmt.Errorf("not a web page but %s", t)
	}
	return articleText(page)
}

func articleText(page []byte) (string, error) {
	r, err := charset.NewReader(bytes.NewReader(page), "")
	if err != nil {
		return "", err
	}
	doc, err := html.Parse(r)
	if err != nil {
		return "", err
	}
	// Prefer the parts that a page marks as its content. Related stories may
	// be marked the same way, so take the longest.
	text := ""
	for _, tag := range []atom.Atom{atom.Article, atom.Main, atom.Body} {
		for n := range doc.Descendants() {
			if n.Type == html.ElementNode && n.DataAtom == tag {
				if t := paragraphs(n); len(t) > len(text) {
					text = t
				}
			}
		}
		if len(strings.Fields(text)) >= minArticleWords {
			return text, nil
		}
	}
	return "", errors.New("no article text on the page")
}

// paragraphs returns the text in the paragraphs below n.
func paragraphs(n *html.Node) string {
	var out []string
	words := 0
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.DataAtom {
			case atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Nav, atom.Footer, atom.Aside, atom.Form, atom.Figure:
				return
			case atom.P:
				if fields := strings.Fields(textOf(n)); len(fields) > 0 && words < maxArticleWords {
					words += len(fields)
					out = append(out, strings.Join(fields, " "))
				}
				return
			}
		}
		for c := range n.ChildNodes() {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(out, "\n\n")
}

func textOf(n *html.Node) string {
	var b strings.Builder
	for d := range n.Descendants() {
		switch {
		case d.Type == html.TextNode && d.Parent.DataAtom != atom.Script && d.Parent.DataAtom != atom.Style:
			b.WriteString(d.Data)
		case d.DataAtom == atom.Br:
			b.WriteByte(' ')
		}
	}
	return b.String()
}
