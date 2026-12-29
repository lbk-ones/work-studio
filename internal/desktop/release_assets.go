package desktop

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var expandedAssetName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func readReleaseAssets(r io.Reader, tag string) ([]githubAsset, error) {
	body := &io.LimitedReader{R: r, N: (512 << 10) + 1}
	doc, err := html.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("解析 GitHub 发布文件列表失败: %w", err)
	}
	if body.N == 0 {
		return nil, errors.New("GitHub 发布文件列表过大")
	}
	prefix := strings.TrimPrefix(releasesPage, "https://github.com") + "/download/" + tag + "/"
	var assets []githubAsset
	for row := range doc.Descendants() {
		if row.DataAtom != atom.Li {
			continue
		}
		if asset, ok := expandedAsset(row, prefix); ok {
			assets = append(assets, asset)
		}
	}
	return assets, nil
}

// A row has one download link. The visible digest and copy button must agree
// when present. Older releases may have neither.
func expandedAsset(row *html.Node, prefix string) (githubAsset, bool) {
	asset := githubAsset{State: "uploaded"}
	for node := range row.Descendants() {
		if node.DataAtom == atom.Li {
			return githubAsset{}, false
		}
		for _, attr := range node.Attr {
			var digest string
			switch {
			case node.DataAtom == atom.A && attr.Key == "href":
				name, ok := strings.CutPrefix(attr.Val, prefix)
				if !ok || asset.Name != "" || !expandedAssetName.MatchString(name) {
					return githubAsset{}, false
				}
				asset.Name = name
			case node.Data == "clipboard-copy" && attr.Key == "value":
				digest = attr.Val
			case node.DataAtom == atom.Span && attr.Key == "class" && slices.Contains(strings.Fields(attr.Val), "Truncate-text"):
				if text := node.FirstChild; text != nil && text.Type == html.TextNode {
					digest = strings.TrimSpace(text.Data)
				}
			}
			if digest != "" {
				if asset.Digest != "" && digest != asset.Digest {
					return githubAsset{}, false
				}
				asset.Digest = digest
			}
		}
	}
	return asset, asset.Name != ""
}
