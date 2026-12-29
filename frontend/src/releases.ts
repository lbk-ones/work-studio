import type { AgentRelease } from '../bindings/work-studio/internal/desktop/models'
export type { AgentRelease }

export const releasesPage = 'https://github.com/lbk-ones/work-studio/releases'

export function releaseTag(version: string) {
  const value = version.trim()
  if (!/^v?(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)$/.test(value)) return ''
  return value.startsWith('v') ? value : 'v' + value
}

function agentFilename(platform: string, arch: string) {
  if (!['windows', 'linux', 'darwin'].includes(platform) || !['amd64', 'arm64'].includes(arch)) return ''
  return `workstudio-agent-${platform}-${arch}.${platform === 'windows' ? 'exe' : 'tar.gz'}`
}

// AgentReleases is newest first. Each platform can finish uploading at a
// different time, so select the first complete asset for this target only.
export function agentReleaseOptions(releases: AgentRelease[], platform: string, arch: string, includePrerelease: boolean) {
  const filename = agentFilename(platform, arch)
  if (!filename) return []
  return releases.filter(item => item.tag && item.tag === releaseTag(item.tag) &&
    (includePrerelease || !item.prerelease) && item.assets?.includes(filename))
}

export function agentDownloadURL(version: string, platform: string, arch: string) {
  const filename = agentFilename(platform, arch)
  if (!filename) return ''
  const tag = releaseTag(version)
  if (!tag && version !== 'latest') return ''
  return tag ? `${releasesPage}/download/${tag}/${filename}` : `${releasesPage}/latest/download/${filename}`
}
