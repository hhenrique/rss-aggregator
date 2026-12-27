package web

import (
	"fmt"
	"html/template"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var policy = func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowElements("picture", "figure", "figcaption")
	p.AllowAttrs("loading").Matching(bluemonday.SpaceSeparatedTokens).OnElements("img")
	p.AllowAttrs("src").OnElements("audio", "video", "source")
	p.AllowAttrs("poster").OnElements("video")
	p.AllowAttrs("controls").OnElements("audio", "video")
	p.AddTargetBlankToFullyQualifiedLinks(true)
	p.RequireNoReferrerOnLinks(true)
	return p
}()

// cleanContent makes a feed's HTML safe to show on our own origin.
func cleanContent(content, itemURL string) template.HTML {
	base, err := url.Parse(itemURL)
	if err != nil {
		base = &url.URL{}
	}
	body := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := html.ParseFragment(strings.NewReader(content), body)
	if err != nil {
		return template.HTML(policy.Sanitize(content))
	}
	for _, n := range nodes {
		body.AppendChild(n)
	}
	var drop []*html.Node
	for n := range body.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.DataAtom {
		case atom.Img:
			if attr(n, "width") == "1" || attr(n, "height") == "1" || strings.Contains(attr(n, "src"), "/tracking/") {
				drop = append(drop, n) // tracking pixel
				continue
			}
			if lazy := attr(n, "data-src"); lazy != "" {
				setAttr(n, "src", lazy)
			}
			setAttr(n, "src", smallerPhoto(attr(n, "src")))
			setAttr(n, "loading", "lazy")
		case atom.Audio, atom.Video:
			setAttr(n, "controls", "")
		case atom.Iframe:
			// Embeds are not allowed to run here: link to them instead.
			n.Data, n.DataAtom = "a", atom.A
			setAttr(n, "href", attr(n, "src"))
			for n.FirstChild != nil {
				n.RemoveChild(n.FirstChild)
			}
			n.AppendChild(&html.Node{Type: html.TextNode, Data: "Open embedded content"})
		}
		// Relative addresses would otherwise point at this app.
		for _, key := range []string{"href", "src", "poster"} {
			if v := attr(n, key); v != "" {
				if u, err := base.Parse(strings.TrimSpace(v)); err == nil {
					setAttr(n, key, u.String())
				}
			}
		}
	}
	for _, n := range drop {
		n.Parent.RemoveChild(n)
	}
	var b strings.Builder
	for n := range body.ChildNodes() {
		if err := html.Render(&b, n); err != nil {
			return template.HTML(policy.Sanitize(content))
		}
	}
	return template.HTML(policy.Sanitize(b.String()))
}

var resize = regexp.MustCompile(`/resize/(\d+)x(\d+)!/`)

// smallerPhoto asks the image service that NPR and others use for a photo that
// suits a phone. Their feeds link to the original, which can take megabytes.
func smallerPhoto(src string) string {
	const width = 1200
	u, err := url.Parse(src)
	if err != nil || !strings.HasSuffix(u.Hostname(), ".brightspotcdn.com") {
		return src
	}
	m := resize.FindStringSubmatch(src)
	if m == nil {
		return src
	}
	w, errW := strconv.Atoi(m[1])
	h, errH := strconv.Atoi(m[2])
	if errW != nil || errH != nil || w <= width {
		return src
	}
	return strings.Replace(src, m[0], fmt.Sprintf("/resize/%dx%d!/", width, h*width/w), 1)
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, value string) {
	for i := range n.Attr {
		if n.Attr[i].Key == key {
			n.Attr[i].Val = value
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: value})
}
