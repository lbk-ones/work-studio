package desktop

import (
	"encoding/xml"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Only graph geometry and text cross the binding. Never accept SVG markup,
// CSS, hrefs, profile settings or a filesystem path from the renderer.
type DatabaseRelationDrawing struct {
	Width  int                    `json:"width"`
	Height int                    `json:"height"`
	Nodes  []DatabaseRelationNode `json:"nodes"`
	Links  []DatabaseRelationLink `json:"links"`
}

type DatabaseRelationNode struct {
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Root    bool   `json:"root"`
	Name    string `json:"name"`
	Scope   string `json:"scope"`
	Summary string `json:"summary"`
	Title   string `json:"title"`
}

type DatabaseRelationLink struct {
	Points []int  `json:"points"`
	Title  string `json:"title"`
}

func renderRelationSVG(g DatabaseRelationDrawing) (string, error) {
	invalid := errors.New("关系图过大或布局无效，请缩小范围")
	if g.Width < 224 || g.Height < 96 || g.Width > 20000 || g.Height > 20000 ||
		len(g.Nodes) < 1 || len(g.Nodes) > 48 || len(g.Links) > 120 {
		return "", invalid
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d">`,
		g.Width, g.Height, g.Width, g.Height)
	b.WriteString(`<title>外键关系图 · 箭头由引用表指向被引用表</title>
<defs><clipPath id="label"><rect x="10" y="6" width="204" height="84"/></clipPath>
<marker id="arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto"><path d="M0 0L10 5L0 10Z" fill="#52748e"/></marker></defs>
<rect width="100%" height="100%" fill="#f6f9fa"/>
<g fill="none" stroke="#52748e" stroke-width="1.6" stroke-linejoin="round" marker-end="url(#arrow)">`)
	for _, edge := range g.Links {
		if len(edge.Title) > 4096 || len(edge.Points) < 4 || len(edge.Points) > 24 || len(edge.Points)%2 != 0 {
			return "", invalid
		}
		b.WriteString(`<polyline points="`)
		for i := 0; i < len(edge.Points); i += 2 {
			x, y := edge.Points[i], edge.Points[i+1]
			if x < 0 || x > g.Width || y < 0 || y > g.Height {
				return "", invalid
			}
			fmt.Fprintf(&b, "%d,%d ", x, y)
		}
		b.WriteString(`"><title>`)
		_ = xml.EscapeText(&b, []byte(edge.Title))
		b.WriteString(`</title></polyline>`)
	}
	b.WriteString(`</g><g font-family="system-ui, sans-serif" fill="#18354b">`)
	for _, n := range g.Nodes {
		if n.X < 0 || n.X > g.Width-224 || n.Y < 0 || n.Y > g.Height-96 ||
			len(n.Name) > 256 || len(n.Scope) > 256 || len(n.Summary) > 256 || len(n.Title) > 4096 {
			return "", invalid
		}
		stroke, fill := "#aec6d1", "#ffffff"
		if n.Root {
			stroke, fill = "#147a71", "#e8f7f4"
		}
		fmt.Fprintf(&b, `<g transform="translate(%d %d)"><title>`, n.X, n.Y)
		_ = xml.EscapeText(&b, []byte(n.Title))
		fmt.Fprintf(&b, `</title><rect width="224" height="96" rx="10" stroke="%s" fill="%s" stroke-width="1.5"/>`, stroke, fill)
		b.WriteString(`<g clip-path="url(#label)"><text x="14" y="24" font-size="12" fill="#46687a">`)
		_ = xml.EscapeText(&b, []byte(n.Scope))
		b.WriteString(`</text><text x="14" y="50" font-size="15" font-weight="600">`)
		_ = xml.EscapeText(&b, []byte(n.Name))
		b.WriteString(`</text><text x="14" y="76" font-size="12" fill="#46687a">`)
		_ = xml.EscapeText(&b, []byte(n.Summary))
		b.WriteString(`</text></g></g>`)
	}
	if b.Len() > 2<<20 {
		return "", invalid
	}
	b.WriteString(`</g></svg>`)
	return b.String(), nil
}

func (s *Service) DatabaseSaveRelationSVG(graph DatabaseRelationDrawing) (string, error) {
	data, err := renderRelationSVG(graph)
	if err != nil {
		return "", err
	}
	path, err := dialogSelection(s.app.Dialog.SaveFile().SetFilename("relations.svg").AddFilter("SVG 关系图", "*.svg").
		AttachToWindow(s.window).PromptForSingleSelection())
	if err != nil || path == "" {
		return "", err
	}
	if !strings.EqualFold(filepath.Ext(path), ".svg") {
		return "", errors.New("关系图只能保存为 .svg 文件")
	}
	return saveDatabaseText(path, data)
}
