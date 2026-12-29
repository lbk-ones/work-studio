package desktop

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const releasesAPI = "https://api.github.com/repos/lbk-ones/work-studio/releases?per_page=30"

type githubRelease struct {
	Tag        string        `json:"tag_name"`
	Draft      bool          `json:"draft"`
	Prerelease bool          `json:"prerelease"`
	Assets     []githubAsset `json:"assets"`
	fromFeed   bool
}

type githubAsset struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Digest string `json:"digest"`
}

// A tag keeps the same vX.Y.Z name when the last build finishes. Only the
// GitHub release flag changes. Upload order and publication order can differ.
func (p releaseProvider) recent(ctx context.Context) ([]githubRelease, error) {
	releases, err := p.apiReleases(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var feedErr error
		releases, feedErr = p.feedReleases(ctx)
		if feedErr != nil {
			return nil, fmt.Errorf("读取 GitHub 发布列表失败 (%v)，读取发布订阅失败: %w", err, feedErr)
		}
	}
	releases = slices.DeleteFunc(releases, func(r githubRelease) bool {
		return r.Draft || !validReleaseTag(r.Tag)
	})
	slices.SortFunc(releases, func(a, b githubRelease) int { return semver.Compare(b.Tag, a.Tag) })
	return releases, nil
}

func (p releaseProvider) apiReleases(ctx context.Context) ([]githubRelease, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releasesAPI, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	client := http.Client{
		Transport: p.transport,
		Timeout:   6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API HTTP %d", resp.StatusCode)
	}
	const limit = 4 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > limit {
		return nil, errors.New("GitHub 发布列表过大")
	}
	var releases []githubRelease
	if err := json.Unmarshal(body, &releases); err != nil {
		return nil, err
	}
	return releases, nil
}

// The public API is rate limited. Atom has no prerelease flag, so only trust
// /latest as stable and treat newer tags as opt-in. Don't guess the status of
// historical tags. Resolve asset rows lazily, only for versions we need.
func (p releaseProvider) feedReleases(ctx context.Context) ([]githubRelease, error) {
	stable, err := p.latest(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := p.get(ctx, ".atom")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	tags, err := readReleaseTags(resp.Body)
	if err != nil {
		return nil, err
	}
	releases := []githubRelease{{Tag: stable, fromFeed: true}}
	for _, tag := range tags {
		if semver.Compare(tag, stable) > 0 {
			releases = append(releases, githubRelease{Tag: tag, Prerelease: true, fromFeed: true})
		}
	}
	return releases, nil
}

func readReleaseTags(r io.Reader) ([]string, error) {
	var feed struct {
		XMLName xml.Name `xml:"feed"`
		Entries []struct {
			Link struct {
				URL string `xml:"href,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}
	if err := xml.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&feed); err != nil {
		return nil, err
	}
	var tags []string
	for _, entry := range feed.Entries {
		if tag, ok := strings.CutPrefix(entry.Link.URL, releasesPage+"/tag/"); ok && validReleaseTag(tag) {
			tags = append(tags, tag)
		}
	}
	return tags, nil
}

func (p releaseProvider) assets(ctx context.Context, rel githubRelease) ([]githubAsset, error) {
	if !rel.fromFeed {
		return rel.Assets, nil
	}
	resp, err := p.get(ctx, "/expanded_assets/"+rel.Tag)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readReleaseAssets(resp.Body, rel.Tag)
}
