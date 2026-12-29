import { databaseSetupIssue, type DatabaseSetup } from './agentSetup.ts'
import type { AgentNode } from './studio'

export function supportsRemoteConfig(node: AgentNode) {
  const os = node.capabilities.platform.os
  return node.management === 'ENABLED' && !!node.address && (!os || os === 'linux')
}

export type AgentSettings = {
  workDir: string
  maxConcurrency: number
  authorizedDirectories: { alias: string; path: string }[]
  redactEnv: string[]
  systemTools: string[]
  shell: { enabled: boolean; allowlistEnabled: boolean; directory: string }
  database: DatabaseSetup
}

function strings(value: unknown): value is string[] {
  return Array.isArray(value) && value.every(item => typeof item === 'string')
}

// 后端只返回运行策略。缺失的字段不能由表单默认值替代，避免意外放开访问限制。
export function agentSettings(content: string): AgentSettings {
  const invalid = new Error('读取的运行配置格式不完整，请重新读取 agent.json')
  let value
  try { value = JSON.parse(content) } catch { throw invalid }
  const { workDir, maxConcurrency, authorizedDirectories, redactEnv, systemTools, shell, database } = value ?? {}
  if (typeof workDir !== 'string' || !Number.isInteger(maxConcurrency) || !strings(redactEnv) || !strings(systemTools) ||
    !authorizedDirectories || typeof authorizedDirectories !== 'object' || Array.isArray(authorizedDirectories) ||
    typeof shell?.enabled !== 'boolean' || typeof shell.allowlistEnabled !== 'boolean' || typeof shell.directory !== 'string' ||
    typeof database?.enabled !== 'boolean' || typeof database.fileAccess !== 'boolean' || typeof database.readOnly !== 'boolean' ||
    !Number.isInteger(database.maxSessions) || !Number.isInteger(database.idleMinutes) || !strings(database.allowedHosts)) throw invalid
  const directories = Object.entries(authorizedDirectories).map(([alias, path]) => {
    if (typeof path !== 'string') throw invalid
    return { alias, path }
  })
  return { workDir, maxConcurrency, authorizedDirectories: directories, redactEnv, systemTools, shell, database }
}

const label = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,79}$/
const absolute = (value: string) => value.startsWith('/') && !/[\0\r\n]/.test(value)

export function settingsIssue(settings: AgentSettings) {
  const { workDir, maxConcurrency, authorizedDirectories, redactEnv, systemTools, shell, database } = settings
  if (workDir && !absolute(workDir)) return '运行设置中的工作目录应为 Linux 绝对路径或留空'
  if (!Number.isInteger(maxConcurrency) || maxConcurrency < 1 || maxConcurrency > 64) return '并发上限应为 1 到 64 的整数'
  if (!strings(redactEnv) || redactEnv.some(key => !key.trim() || /[=\0\r\n]/.test(key))) return '请填写有效的脱敏变量名，不含等号或换行'
  if (!strings(systemTools) || systemTools.some(tool => !label.test(tool))) return '系统工具名应以字母或数字开头，只能包含字母、数字、点、下划线和短横线，最多 80 个字符'
  const aliases = new Set<string>()
  for (const { alias, path } of authorizedDirectories) {
    if (!label.test(alias)) return '授权目录别名应以字母或数字开头，只能包含字母、数字、点、下划线和短横线，最多 80 个字符'
    if (aliases.has(alias)) return '授权目录别名不能重复'
    if (!absolute(path)) return '授权目录必须填写 Linux 绝对路径'
    aliases.add(alias)
  }
  if (shell.directory && !absolute(shell.directory)) return 'Shell 初始目录应为 Linux 绝对路径或留空'
  if (!strings(database.allowedHosts)) return '请检查数据库目标列表'
  return databaseSetupIssue({ ...database, enabled: true })
}

export function settingsContent(settings: AgentSettings) {
  const error = settingsIssue(settings)
  if (error) throw new Error(error)
  return JSON.stringify({
    ...settings,
    authorizedDirectories: Object.fromEntries(settings.authorizedDirectories.map(row => [row.alias, row.path])),
  })
}

const labels: Record<keyof AgentSettings, string> = {
  workDir: '工作目录', maxConcurrency: '并发上限', authorizedDirectories: '授权目录',
  redactEnv: '日志脱敏', systemTools: '系统工具', shell: 'Agent Shell', database: '数据库中转',
}

export function changedSettings(original: AgentSettings, draft: AgentSettings) {
  return (Object.keys(labels) as (keyof AgentSettings)[])
    .filter(key => JSON.stringify(original[key]) !== JSON.stringify(draft[key]))
    .map(key => labels[key])
}
