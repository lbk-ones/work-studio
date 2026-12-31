import type { Cell, Request } from '../database/api'

export type Product = 'kafka' | 'rocketmq' | 'nacos' | 'rabbitmq'
export type Listing = 'summary' | 'topics' | 'brokers' | 'groups' | 'services' | 'configs' | 'queues' | 'exchanges' | 'nodes'
type Detail = 'topic' | 'instances' | 'queue'
export type Operation = Listing | Detail
export type Page = {
  tab: Listing
  offset: number
  search: string
  group: string
  selected?: { name: string; group?: string }
}
type Tab = {
  id: Listing
  title: string
  placeholder?: string
  group?: boolean
  detail?: { id: Detail; title: string; placeholder?: string }
}
const overview: Tab = { id: 'summary', title: '概览' }
const brokers: Tab = { id: 'brokers', title: 'Broker 节点', placeholder: '筛选节点信息' }
export const browserTabs: Record<Product, Tab[]> = {
  kafka: [
    overview,
    { id: 'topics', title: '主题', placeholder: '搜索主题名', detail: { id: 'topic', title: '分区', placeholder: '筛选分区信息' } },
    brokers,
    { id: 'groups', title: '消费组', placeholder: '筛选组名、协议或状态' },
  ],
  nacos: [
    overview,
    { id: 'configs', title: '配置', placeholder: '搜索配置 ID', group: true },
    { id: 'services', title: '服务', placeholder: '搜索服务名', group: true, detail: { id: 'instances', title: '服务实例', placeholder: '筛选实例 IP' } },
  ],
  rabbitmq: [
    overview,
    { id: 'queues', title: '队列', placeholder: '搜索队列名', detail: { id: 'queue', title: '队列详情' } },
    { id: 'exchanges', title: '交换器', placeholder: '搜索交换器名' },
    { id: 'nodes', title: '集群节点', placeholder: '搜索节点名' },
  ],
  rocketmq: [
    overview,
    { id: 'topics', title: '主题', placeholder: '搜索主题名', detail: { id: 'topic', title: '主题路由', placeholder: '筛选 Broker 或路由信息' } },
    brokers,
  ],
}
export const pageSize = 50

export function listPage(tab: Listing = 'summary'): Page {
  return { tab, offset: 0, search: '', group: '' }
}

export function detailPage(page: Page, row: Cell[]): Page | undefined {
  const [name, group] = row
  if (!name || name === '（已隐藏）' || name === '（已省略）') return
  if (page.tab === 'services') {
    if (group === '（已隐藏）' || group === '（已省略）') return
    return { ...listPage(page.tab), selected: { name, group: group || 'DEFAULT_GROUP' } }
  }
  if (page.tab === 'topics' || page.tab === 'queues') return { ...listPage(page.tab), selected: { name } }
}

export function middlewareRequest(product: Product, page: Page): Request {
  const tab = browserTabs[product]?.find(item => item.id === page.tab)
  const view = page.selected ? tab?.detail : tab
  if (!tab || !view || page.selected && !page.selected.name || !Number.isSafeInteger(page.offset) ||
    page.offset < 0 || page.offset > 1_000_000 || page.offset % pageSize !== 0) throw new Error('无效的中间件查询')
  const req: Request = { action: 'nativeRead', sql: view.id, offset: page.offset, limit: pageSize }
  if (page.selected) req.table = page.selected.name
  const group = page.selected ? page.selected.group : page.group.trim()
  if (tab.group && group) req.schema = group
  if (view.placeholder && page.search.trim()) req.search = page.search.trim()
  return req
}

const labels: Record<string, string> = {
  endpoint: '连接地址', clusterId: '集群 ID', controllerId: '控制器 ID', brokers: 'Broker 数',
  metadataVersion: '元数据协议版本', transport: '传输方式', brokerId: 'Broker ID', host: '主机', port: '端口',
  rack: '机架', controller: '控制器', topic: '主题', partitions: '分区数', underReplicated: '副本同步不足',
  unavailable: '异常分区', internal: '内部主题', errorCode: '错误码', partition: '分区', leader: 'Leader',
  leaderEpoch: 'Leader 任期', replicas: '副本', isr: '同步副本 ISR', offlineReplicas: '离线副本',
  group: '消费组', protocol: '协议', state: '状态', type: '类型', nameServer: 'NameServer 地址',
  clusters: '集群数', nodes: '节点数', tls: '启用 TLS', broker: 'Broker 名称', cluster: '集群', address: '节点地址',
  zone: '可用区', readQueues: '读队列数', writeQueues: '写队列数', readable: '路由可读', writable: '路由可写',
  perm: '权限值', topicSysFlag: '主题标记', masterAddress: '主节点地址',
}

export function columnTitle(name: string): string {
  return labels[name] || name
}

// Only format known boolean fields. A queue or service may itself be called
// "true", and string counters may exceed JavaScript's exact integer range.
const flags = new Set(['controller', 'internal', 'tls', 'readable', 'writable', '启用', '健康', '临时', '鉴权', '保护中',
  '持久化', '自动删除', '内部', '运行中', '内存告警', '磁盘告警'])
export function displayCell(name: string, value: Cell | undefined): string {
  if (value == null || value === '') return '—'
  if (flags.has(name) && (value === 'true' || value === 'false')) return value === 'true' ? '是' : '否'
  return value
}

export function warningCell(name: string, value: Cell | undefined): boolean {
  if (!value) return false
  switch (name) {
    case 'unavailable': case 'underReplicated': case 'errorCode': return value !== '0'
    case 'offlineReplicas': return value !== '[]' && value !== 'null'
    case 'leader': return value === '-1'
    case '健康': case '运行中': return value === 'false'
    case '内存告警': case '磁盘告警': case '保护中': return value === 'true'
    default: return false
  }
}
