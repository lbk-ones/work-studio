import type { DatabaseEnvironment, Pipeline } from '../../bindings/work-studio/internal/studio/models'
import type { Profile } from './api'
import { engineNames, profileEngine } from './engineTemplate'

export type Environment = DatabaseEnvironment
export const stages: Record<string, string> = { dev: '开发', test: '测试', staging: '预发布', production: '生产' }
export const labels: Record<string, string> = { check: '发布前校验', monitor: '监控快照', pipeline: '流水线校验' }
export const metrics: Record<string, string> = {
  running: '运行中', waiting: '等待', sessions: '会话', transactions: '事务', deadlocks: '死锁', slow: '慢查询', queries: '查询',
}

export const supportedProfile = (profile: Profile) =>
  !!profile.database && ['mysql', 'postgresql'].includes(profileEngine(profile))

export function profileLabel(profile: Profile, agents: Map<string,string>) {
  const route = profile.agentId === 'local' ? '本机' : agents.get(profile.agentId) || 'Agent 不可用'
  return [profile.production && '生产', profile.name, engineNames[profileEngine(profile)], route, profile.database].filter(Boolean).join(' · ')
}

export function environmentDraft(projectId: string, profile?: Profile): Environment {
  const engine = profile && profileEngine(profile) || ''
  return {
    id: '', projectId, name: '', stage: 'dev', profileId: profile?.id ?? '', engine,
    scope: engine === 'postgresql' ? 'public' : profile?.database ?? '', production: !!profile?.production,
    pipelineId: '', pipelineVersion: 0, revision: '',
  }
}

export function selectablePipelines(pipelines: Pipeline[], projectId: string) {
  return pipelines.filter(p => !p.builtin && p.version > 0 && (!p.projectId || p.projectId === projectId))
}

export function peers(current: Environment, items: Environment[]) {
  if (current.problem) return []
  return items.filter(item => !item.problem && item.id !== current.id && item.projectId === current.projectId &&
    item.engine === current.engine && (item.profileId !== current.profileId || item.scope !== current.scope))
}
