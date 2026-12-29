package desktop

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

func githubTestService(t *testing.T, current string, transport releaseTransport) *Service {
	t.Helper()
	u := updater.New(updateTestHost{})
	if err := u.Init(updater.Config{
		CurrentVersion: current, Platform: "windows", Arch: "amd64", Window: updater.WindowNone,
		Providers: []updater.Provider{releaseProvider{transport: transport}},
	}); err != nil {
		t.Fatal(err)
	}
	return &Service{app: &application.App{Updater: u}}
}

func TestGitHubReleaseSelection(t *testing.T) {
	pkg := fmt.Sprintf(`{"name":%q,"state":"uploaded","digest":"sha256:%x"}`, testPackage, sha256.Sum256([]byte("package")))
	list := `[
		{"tag_name":"v1.0.8"},
		{"tag_name":"v1.0.9","prerelease":true,"assets":[` + pkg + `]},
		{"tag_name":"v1.0.14-rc.1","prerelease":true,"assets":[` + pkg + `]},
		{"tag_name":"v1.0.13","draft":true,"assets":[` + pkg + `]},
		{"tag_name":"v1.0.12","prerelease":true,"assets":[{"name":"workstudio-linux-amd64.tar.gz","state":"uploaded"}]},
		{"tag_name":"v1.0.11","prerelease":true,"assets":[{"name":"` + testPackage + `","state":"starter"}]},
		{"tag_name":"v1.0.10","prerelease":true,"assets":[` + pkg + `]}
	]`
	var calls []string
	rt := func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.String())
		switch r.URL.String() {
		case releasesPage + "/latest":
			return releaseResponse(302, releasesPage+"/tag/v1.0.8", ""), nil
		case releasesAPI:
			return releaseResponse(200, "", list), nil
		}
		t.Fatalf("unexpected request %s", r.URL)
		return nil, nil
	}
	s := githubTestService(t, "1.0.8", rt)
	for _, include := range []bool{false, true, false} {
		rel, err := s.CheckForUpdate(t.Context(), include)
		if err != nil || (rel != nil) != include || (include && (rel.Version != "1.0.10" || !rel.Prerelease)) {
			t.Fatalf("include prerelease=%v: %+v, %v", include, rel, err)
		}
	}
	if err := s.DownloadUpdate(t.Context()); err == nil || s.updateDigest != "" {
		t.Fatalf("stale prerelease remained available: %v", err)
	}
	if !slices.Equal(calls, []string{releasesPage + "/latest", releasesAPI, releasesPage + "/latest"}) {
		t.Fatalf("unexpected discovery calls %v", calls)
	}
	if rel, err := githubTestService(t, "1.0.12", rt).CheckForUpdate(t.Context(), true); err != nil || rel != nil {
		t.Fatalf("offered an older release: %+v, %v", rel, err)
	}
	if rel, err := githubTestService(t, "1.0.10", rt).CheckForUpdate(t.Context(), true); rel != nil || err == nil || !strings.Contains(err.Error(), testPackage) {
		t.Fatalf("expected a missing platform package: %+v, %v", rel, err)
	}
}

func TestGitHubReleaseDownload(t *testing.T) {
	const artifact = "test payload"
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(artifact)))
	pkg := githubAsset{Name: testPackage, State: "uploaded", Digest: "sha256:" + sum}
	manifest := githubAsset{Name: "SHA256SUMS", State: "uploaded"}
	for _, tc := range []struct {
		name       string
		prerelease bool
		assets     []githubAsset
		body       string
	}{
		{"asset digest", true, []githubAsset{pkg}, artifact},
		{"changed payload", true, []githubAsset{pkg}, "tampered"},
		{"manifest", true, []githubAsset{{Name: testPackage, State: "uploaded"}, manifest}, artifact},
		{"stable", false, []githubAsset{pkg, manifest}, artifact},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list, err := json.Marshal([]githubRelease{{Tag: "v1.0.10", Prerelease: tc.prerelease, Assets: tc.assets}})
			if err != nil {
				t.Fatal(err)
			}
			const prefix = releasesPage + "/download/v1.0.10/"
			calls := []string{releasesAPI}
			if slices.Contains(tc.assets, manifest) {
				calls = append(calls, prefix+"SHA256SUMS")
			}
			calls = append(calls, prefix+testPackage)
			s := githubTestService(t, "1.0.8", func(r *http.Request) (*http.Response, error) {
				if len(calls) == 0 || calls[0] != r.URL.String() {
					t.Fatalf("unexpected request %s, remaining %v", r.URL, calls)
				}
				calls = calls[1:]
				switch r.URL.String() {
				case releasesAPI:
					return releaseResponse(200, "", string(list)), nil
				case prefix + "SHA256SUMS":
					return releaseResponse(200, "", sum+"  "+testPackage), nil
				default:
					return releaseResponse(200, "", tc.body), nil
				}
			})
			rel, err := s.CheckForUpdate(t.Context(), true)
			if err != nil || rel == nil || rel.Version != "1.0.10" || rel.Prerelease != tc.prerelease || s.updateDigest != sum {
				t.Fatalf("check: %+v, %v, digest %q", rel, err, s.updateDigest)
			}
			err = s.DownloadUpdate(t.Context())
			u := s.app.Updater
			staged := u.DownloadedPath()
			if staged != "" {
				defer os.Remove(filepath.Dir(staged))
				defer os.Remove(staged)
			}
			if len(calls) != 0 {
				t.Fatalf("missing requests %v: %v", calls, err)
			}
			if tc.body != artifact {
				if err == nil || !strings.Contains(err.Error(), "digest mismatch") || staged != "" || u.State() != updater.StateError {
					t.Fatalf("expected digest rejection, state=%s: %v", u.State(), err)
				}
				return
			}
			if err != nil || u.State() != updater.StateReady {
				t.Fatalf("download: %v, state=%s", err, u.State())
			}
			if data, err := os.ReadFile(staged); err != nil || string(data) != artifact {
				t.Fatalf("staged package: %q, %v", data, err)
			}
			if _, err := s.CheckForUpdate(t.Context(), false); err == nil || s.updateDigest != sum {
				t.Fatalf("staged update replaced: %v", err)
			}
		})
	}
}

func TestGitHubPrereleaseRejectsInvalidDigest(t *testing.T) {
	sum := strings.Repeat("a", 64)
	for name, digest := range map[string]string{
		"missing": "", "no prefix": sum, "wrong algorithm": "sha512:" + sum,
		"invalid": "sha256:" + strings.Repeat("z", 64), "short": "sha256:" + sum[2:], "duplicate": "sha256:" + sum,
	} {
		t.Run(name, func(t *testing.T) {
			pkg := fmt.Sprintf(`{"name":%q,"state":"uploaded","digest":%q}`, testPackage, digest)
			if name == "duplicate" {
				pkg += "," + pkg
			}
			s := githubTestService(t, "1.0.8", func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != releasesAPI {
					t.Fatalf("unexpected request %s", r.URL)
				}
				return releaseResponse(200, "", `[{"tag_name":"v1.0.10","prerelease":true,"assets":[`+pkg+`]}]`), nil
			})
			if rel, err := s.CheckForUpdate(t.Context(), true); err == nil || rel != nil || s.updateDigest != "" {
				t.Fatalf("accepted invalid digest: %+v, %v", rel, err)
			}
		})
	}
}

func TestGitHubAgentReleases(t *testing.T) {
	p := releaseProvider{transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != releasesAPI {
			t.Fatalf("unexpected request %s", r.URL)
		}
		return releaseResponse(200, "", `[
			{"tag_name":"v1.0.9","assets":[{"name":"workstudio-agent-linux-arm64.tar.gz","state":"uploaded"}]},
			{"tag_name":"v1.0.13","draft":true},
			{"tag_name":"v1.0.12-rc.1","prerelease":true},
			{"tag_name":"v1.0.10","prerelease":true,"assets":[
				{"name":"workstudio-windows-amd64.exe","state":"uploaded"},
				{"name":"workstudio-agent-windows-amd64.exe","state":"uploaded"},
				{"name":"workstudio-agent-linux-amd64.tar.gz","state":"starter"}]}
		]`), nil
	})}
	want := []AgentRelease{
		{Tag: "v1.0.10", Prerelease: true, Assets: []string{"workstudio-agent-windows-amd64.exe"}},
		{Tag: "v1.0.9", Assets: []string{"workstudio-agent-linux-arm64.tar.gz"}},
	}
	if got, err := p.agentReleases(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Agent releases: %+v, %v", got, err)
	}
}

func TestGitHubReleaseRateLimit(t *testing.T) {
	const agent = "workstudio-agent-linux-arm64.tar.gz"
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("partial build")))
	row := func(tag, name string) string {
		return `<li><a href="/lbk-ones/work-studio/releases/download/` + tag + "/" + name +
			`">download</a><clipboard-copy value="sha256:` + sum + `"></clipboard-copy></li>`
	}
	rt := releaseTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case releasesAPI:
			return releaseResponse(403, "", "rate limit exceeded"), nil
		case releasesPage + "/latest":
			return releaseResponse(302, releasesPage+"/tag/v1.0.9", ""), nil
		case releasesPage + ".atom":
			return releaseResponse(200, "", `<feed>
				<entry><link href="`+releasesPage+`/tag/v1.0.8"/></entry>
				<entry><link href="`+releasesPage+`/tag/v1.0.9"/></entry>
				<entry><link href="`+releasesPage+`/tag/v1.0.10"/></entry>
			</feed>`), nil
		case releasesPage + "/expanded_assets/v1.0.9":
			return releaseResponse(200, "", row("v1.0.9", agent)), nil
		case releasesPage + "/expanded_assets/v1.0.10":
			return releaseResponse(200, "", row("v1.0.10", agent)+row("v1.0.10", testPackage)), nil
		}
		t.Fatalf("unexpected request %s", r.URL)
		return nil, nil
	})
	s := githubTestService(t, "1.0.9", rt)
	rel, err := s.CheckForUpdate(t.Context(), true)
	if err != nil || rel == nil || !rel.Prerelease || rel.Version != "1.0.10" || s.updateDigest != sum {
		t.Fatalf("check via feed: %+v, %v, digest %q", rel, err, s.updateDigest)
	}
	got, err := (releaseProvider{transport: rt}).agentReleases(t.Context())
	want := []AgentRelease{
		{Tag: "v1.0.10", Prerelease: true, Assets: []string{agent}},
		{Tag: "v1.0.9", Assets: []string{agent}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Agent packages via feed: %+v, %v", got, err)
	}
}
