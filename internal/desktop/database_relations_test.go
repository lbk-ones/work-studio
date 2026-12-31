package desktop

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDatabaseRelationSVG(t *testing.T) {
	const caption = `parent </title><script>alert("boom")</script> & 中文`
	graph := DatabaseRelationDrawing{Width: 350, Height: 160,
		Nodes: []DatabaseRelationNode{{X: 50, Y: 34, Root: true, Name: caption, Scope: "test", Summary: "a → b", Title: caption}},
		Links: []DatabaseRelationLink{{Title: caption, Points: []int{274, 45, 305, 45, 305, 95, 274, 95}}}}
	data, err := renderRelationSVG(graph)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(data, "<script") || !strings.Contains(data, "&lt;script&gt;") {
		t.Fatal("unsafe SVG text")
	}
	decoder := xml.NewDecoder(strings.NewReader(data))
	count := 0
	for {
		tok, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if txt, ok := tok.(xml.CharData); ok && string(txt) == caption {
			count++
		}
	}
	if count != 3 {
		t.Fatalf("SVG lost captions: found %d", count)
	}
	path := filepath.Join(t.TempDir(), "关系图.svg")
	if file, err := saveDatabaseText(path, data); err != nil || file != "关系图.svg" {
		t.Fatal(file, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != data {
		t.Fatal("saved SVG differs", err)
	}
	for _, invalid := range []DatabaseRelationDrawing{
		{Width: 100, Height: 160, Nodes: graph.Nodes},
		{Width: 350, Height: 160, Nodes: make([]DatabaseRelationNode, 49)},
		{Width: 350, Height: 160, Nodes: graph.Nodes, Links: make([]DatabaseRelationLink, 121)},
		{Width: 350, Height: 160, Nodes: graph.Nodes, Links: []DatabaseRelationLink{{Points: []int{4, 9, 27, 44, 55}}}},
		{Width: 350, Height: 160, Nodes: graph.Nodes, Links: []DatabaseRelationLink{{Points: []int{4, 9, 27, -1}}}},
		{Width: 350, Height: 160, Nodes: []DatabaseRelationNode{{Title: strings.Repeat("x", 4097)}}},
		{Width: 350, Height: 160, Nodes: []DatabaseRelationNode{{X: 140}}},
	} {
		if _, err := renderRelationSVG(invalid); err == nil {
			t.Fatal("accepted invalid graph")
		}
	}
}
