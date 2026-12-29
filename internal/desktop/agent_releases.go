package desktop

import (
	"context"
	"strings"
	"time"
)

type AgentRelease struct {
	Tag        string   `json:"tag"`
	Prerelease bool     `json:"prerelease"`
	Assets     []string `json:"assets"`
}

// AgentReleases returns uploaded filenames so changing the target OS or CPU
// in the download dialog doesn't need another network request.
func (s *Service) AgentReleases(ctx context.Context) ([]AgentRelease, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return (releaseProvider{}).agentReleases(ctx)
}

func (p releaseProvider) agentReleases(ctx context.Context) ([]AgentRelease, error) {
	releases, err := p.recent(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]AgentRelease, 0, len(releases))
	for _, rel := range releases {
		assets, err := p.assets(ctx, rel)
		if err != nil {
			return nil, err
		}
		entry := AgentRelease{Tag: rel.Tag, Prerelease: rel.Prerelease, Assets: []string{}}
		for _, asset := range assets {
			if asset.State == "uploaded" && strings.HasPrefix(asset.Name, "workstudio-agent-") {
				entry.Assets = append(entry.Assets, asset.Name)
			}
		}
		result = append(result, entry)
	}
	return result, nil
}
