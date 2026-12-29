package desktop

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadReleaseAssets(t *testing.T) {
	const prefix = "/lbk-ones/work-studio/releases/download/v1.0.39/"
	digest := "sha256:" + strings.Repeat("a", 64)
	label := `<span class="Truncate-text">` + digest + `</span>`
	button := `<clipboard-copy value="` + digest + `"></clipboard-copy>`
	link := func(path string) string {
		return `<a href="` + path + `"><span>display name</span></a>`
	}
	fragment := `<div>` + link(prefix+"outside") + label + `</div>
	<ul>
		<li class="Box-row"><div>` + link(prefix+"workstudio-windows-amd64.exe") + `</div><div>` + label + button + `</div></li>
		<li>` + link(prefix+"legacy") + `<p>` + digest + `</p></li>
		<li>` + label + `</li>
		<li>` + link(prefix+"clipboard") + button + `</li>
		<li>` + link(prefix+"display") + label + `</li>
		<li>` + link(prefix+"one") + link(prefix+"two") + label + `</li>
		<li>` + link(prefix+"conflict") + label + strings.ReplaceAll(button, "aaaa", "bbbb") + `</li>
		<li>` + link(prefix+"sub/file") + label + `</li>
		<li>` + link(prefix+"file?redirect") + label + `</li>
		<li>` + link("/lbk-ones/work-studio/releases/download/v1.0.390/file") + label + `</li>
		<li>` + link("/other/work-studio/releases/download/v1.0.39/file") + label + `</li>
		<li>` + link("https://example.com"+prefix+"file") + label + `</li>
	</ul>`
	want := []githubAsset{
		{Name: "workstudio-windows-amd64.exe", State: "uploaded", Digest: digest},
		{Name: "legacy", State: "uploaded"},
		{Name: "clipboard", State: "uploaded", Digest: digest},
		{Name: "display", State: "uploaded", Digest: digest},
	}
	got, err := readReleaseAssets(strings.NewReader(fragment), "v1.0.39")
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("assets = %#v, err = %v", got, err)
	}
}

func TestReadReleaseAssetsErrors(t *testing.T) {
	broken := errors.New("broken response")
	if _, err := readReleaseAssets(iotest.ErrReader(broken), "v1.0.39"); !errors.Is(err, broken) {
		t.Fatalf("read error = %v", err)
	}
	if _, err := readReleaseAssets(strings.NewReader(strings.Repeat(" ", (512<<10)+1)), "v1.0.39"); err == nil {
		t.Fatal("accepted oversized fragment")
	}
}
