import type { AgentNode } from '../studio'
import type { Profile, Settings } from '../database/api'
import { certificatePem } from '../database/connection.ts'
import { connectionTemplate, engineNames, middlewareEngine } from '../database/engineTemplate.ts'

export const middlewareTypes = ['kafka', 'nacos', 'rabbitmq', 'rocketmq'] as const
export type MiddlewareType = typeof middlewareTypes[number]

export function middlewareDefaults(engine: string) {
  const template = connectionTemplate(engine)
  return {
    engine, driverId: engine + '@builtin', port: template.port, database: template.database ?? '',
    ssl: false, trustedCertificate: '', user: '', readOnly: true,
  }
}

export function middlewareName(profile: Profile) {
  return (engineNames[profile.engine] ?? profile.engine) + ' · ' + profile.host.trim() + ':' + profile.port
}

export function agentIssue(agent: AgentNode | undefined) {
  if (!agent || agent.management === 'REVOKED') return '原 Agent 已失效，请重新选择连接方式'
  if (agent.connection !== 'ONLINE') return 'Agent 离线，可保存配置，待节点上线后再连接'
  if (!agent.address.startsWith('https://')) return 'Agent 需要启用 HTTPS，才能转发中间件连接'
  if (!agent.capabilities.database?.enabled) return 'Agent 未启用数据库中转，请先开启 database.enabled'
  return ''
}

const identity = ['agentId', 'engine', 'driverId', 'host', 'port', 'database', 'user', 'ssl', 'trustedCertificate'] as const
export function middlewareTargetChanged(profile: Profile, before?: Profile) {
  if (!before?.hasPassword) return false
  return identity.some(key => (profile[key] ?? '') !== (before[key] ?? '')) ||
    Object.keys(before.options ?? {}).length !== 0
}

const bytes = (value: string) => new TextEncoder().encode(value).length
const invalidText = (value: string) => /[\u0000-\u001f\u007f]/.test(value)

function validHost(host: string) {
  if (!host || bytes(host) > 255 || /[\s,/?#@;%\\]/.test(host) || invalidText(host)) return false
  if (!host.includes(':')) return !/[\[\]]/.test(host)
  const literal = host.startsWith('[') ? host : '[' + host + ']'
  try {
    const address = new URL('https://' + literal)
    return literal.endsWith(']') && !address.port && address.hostname.startsWith('[')
  } catch { return false }
}

export function middlewareSettings(input: Profile, before: Profile | undefined, password: string,
                                   clearPassword: boolean, connecting: boolean): Settings {
  const engine = input.engine
  if (!middlewareEngine(engine) || !middlewareTypes.some(id => id === engine)) throw new Error('请选择支持的中间件类型')
  const profile: Profile = {
    ...input, name: input.name.trim() || middlewareName(input), group: input.group.trim(), host: input.host.trim(),
    database: ['rabbitmq', 'nacos'].includes(engine) ? input.database.trim() || middlewareDefaults(engine).database : '',
    user: engine === 'rocketmq' ? '' : input.user.trim(), driverId: engine + '@builtin', readOnly: true,
    trustedCertificate: '',
  }
  delete profile.options
  delete profile.jdkVersion
  if (!profile.agentId) throw new Error('请选择本机或 Agent')
  if (!validHost(profile.host)) throw new Error('请填写主机名或 IP，端口单独填写')
  if (profile.host.startsWith('[')) profile.host = profile.host.slice(1, -1)
  if (!Number.isInteger(profile.port) || profile.port < 1 || profile.port > 65535) throw new Error('端口应为 1 到 65535 的整数')
  if (bytes(profile.name) > 200 || bytes(profile.group) > 200) throw new Error('名称和分组各不能超过 200 字节')
  if (invalidText(profile.user + profile.database) || bytes(profile.user) > 255 || bytes(profile.database) > 255)
    throw new Error('账号和查询范围各不能超过 255 字节，且不能包含控制字符')
  if (engine === 'rabbitmq' && (profile.user.includes(':') || profile.database.includes('\\') ||
      profile.database.split('/').some(s => s === '.' || s === '..')))
    throw new Error('请检查 RabbitMQ 账号和虚拟主机名称')
  if (profile.ssl && input.trustedCertificate?.trim()) {
    if (bytes(input.trustedCertificate) > 65536) throw new Error('证书不能超过 64 KiB')
    profile.trustedCertificate = certificatePem(input.trustedCertificate.replace(/\r\n/g, '\n'))
  }
  if (clearPassword) password = ''
  if (bytes(password) > 8192 || password.includes('\0')) throw new Error('密码不能超过 8192 字节或含有 NUL 字符')
  if (middlewareTargetChanged(profile, before) && !password && !clearPassword)
    throw new Error('连接目标已变更，请重新输入密码或清除原密码')
  const hasSecret = !!password || !!before?.hasPassword && !clearPassword
  // Removing a saved password remains possible offline. The resulting
  // profile cannot be tested or opened until required credentials are entered.
  const removing = !connecting && clearPassword && !!before?.hasPassword
  if (engine === 'rocketmq' && hasSecret) throw new Error('RocketMQ NameServer 仅支持匿名访问，请清除原密码')
  if (engine === 'kafka' && (profile.user || hasSecret) && !profile.ssl && !removing)
    throw new Error('Kafka 的 SASL/PLAIN 认证需要启用 TLS')
  if (engine === 'rabbitmq' && (!profile.user || !hasSecret) && !removing) throw new Error('请填写 RabbitMQ 管理账号和密码')
  if (!!profile.user !== hasSecret && !removing) throw new Error('请同时填写用户名和密码，或同时留空以匿名访问')
  return { profile, password, clearPassword }
}
