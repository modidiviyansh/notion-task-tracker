package core

import (
	"bytes"
	"html/template"
	"net/url"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Raw HTML stays off (goldmark's default).
var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(parser.WithASTTransformers(util.Prioritized(linkRules{}, 999))),
)

// Markdown renders untrusted Markdown to safe HTML and links UP-12 to its task.
// The link reveals nothing: the task page checks who may see it.
func (a *App) Markdown(src string) template.HTML {
	var out bytes.Buffer
	if err := md.Convert([]byte(src), &out); err != nil {
		a.Log.Error("markdown", "error", err)
		return template.HTML(template.HTMLEscapeString(src))
	}
	return template.HTML(out.String())
}

// safeLink allows http, https, mailto and relative destinations only.
func safeLink(dest []byte) bool {
	u, err := url.Parse(string(util.URLEscape(dest, true))) // as the renderer will write it
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "", "http", "https", "mailto":
		return true
	}
	return false
}

type linkRules struct{}

func (linkRules) Transform(doc *ast.Document, reader text.Reader, _ parser.Context) {
	source := reader.Source()
	var texts []*ast.Text
	var unsafe []ast.Node
	ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch x := n.(type) {
		case *ast.Link:
			if !safeLink(x.Destination) {
				unsafe = append(unsafe, x)
			}
		case *ast.Image:
			if !safeLink(x.Destination) {
				unsafe = append(unsafe, x)
			}
		case *ast.AutoLink:
			if x.AutoLinkType != ast.AutoLinkEmail && !safeLink(x.URL(source)) {
				unsafe = append(unsafe, x)
			}
		case *ast.Text:
			for p := x.Parent(); p != nil; p = p.Parent() {
				switch p.Kind() {
				case ast.KindLink, ast.KindImage, ast.KindCodeSpan, ast.KindAutoLink:
					return ast.WalkContinue, nil
				}
			}
			if !x.IsRaw() {
				texts = append(texts, x)
			}
		}
		return ast.WalkContinue, nil
	})

	for _, t := range texts {
		seg := t.Segment
		for _, m := range keySpans(source, seg.Start, seg.Stop) {
			id, err := strconv.ParseInt(string(source[m[0]+3:m[1]]), 10, 64)
			if err != nil {
				continue
			}
			parent := t.Parent()
			if m[0] > t.Segment.Start {
				parent.InsertBefore(parent, t, ast.NewTextSegment(text.NewSegment(t.Segment.Start, m[0])))
			}
			link := ast.NewLink()
			link.Destination = []byte("/tasks/" + strconv.FormatInt(id, 10))
			link.AppendChild(link, ast.NewTextSegment(text.NewSegment(m[0], m[1])))
			parent.InsertBefore(parent, t, link)
			// t keeps the rest, and with it any line break that followed.
			t.Segment = text.NewSegment(m[1], t.Segment.Stop)
		}
	}

	// Innermost first, so a bad image inside a bad link unwraps cleanly.
	for i := len(unsafe) - 1; i >= 0; i-- {
		n := unsafe[i]
		parent := n.Parent()
		if auto, ok := n.(*ast.AutoLink); ok {
			parent.ReplaceChild(parent, n, ast.NewString(auto.Label(source)))
			continue
		}
		for c := n.FirstChild(); c != nil; c = n.FirstChild() {
			parent.InsertBefore(parent, n, c)
		}
		parent.RemoveChild(parent, n)
	}
}
