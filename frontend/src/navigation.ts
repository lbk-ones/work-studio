import { Activity, Blocks, Braces, Database, DatabaseZap, FolderKanban, GitFork, KeyRound,
  LayoutDashboard, MonitorCheck, Network, Package, Server, SquareTerminal, Terminal, Wrench } from 'lucide-vue-next'

export const groups = [
  { id: 'cicd', name: 'CI/CD', items: [
    { path: '/', name: '工作台', short: '总览', icon: LayoutDashboard },
    { path: '/projects', name: '项目管理', short: '项目', icon: FolderKanban },
    { path: '/pipelines', name: '流水线', short: '编排', icon: GitFork },
    { path: '/executions', name: '执行中心', short: '执行', icon: Activity },
    { path: '/artifacts', name: '制品管理', short: '制品', icon: Package },
    { path: '/parameters', name: '参数和变量', short: '参数', icon: Braces },
    { path: '/components', name: '组件库', short: '组件', icon: Blocks },
    { path: '/tools', name: '工具链', short: '工具', icon: Wrench },
  ] },
  { id: 'credentials', name: '凭证管理', items: [
    { path: '/credentials', name: '凭证管理', short: '凭证', icon: KeyRound },
  ] },
  { id: 'database', name: '数据库', items: [
    { path: '/database', name: '本地数据库', short: '本地', icon: Database },
    { path: '/agent-database', name: 'Agent 数据库', short: '中转', icon: DatabaseZap },
    { path: '/middleware', name: '中间件', short: '消息配置', icon: Network },
  ] },
  { id: 'remote', name: '远程运维', short: '运维', items: [
    { path: '/agents', name: '远程 Agent', short: '节点', icon: Server },
    { path: '/agent-monitor', name: '主机监控', short: '监控', icon: MonitorCheck },
    { path: '/agent-shell', name: 'Agent Shell', short: '节点终端', icon: Terminal },
    { path: '/ssh-shell', name: 'SSH 终端', short: '直连终端', icon: SquareTerminal },
  ] },
].map(group => ({
  ...group, short: group.short ?? group.name, collapsible: group.items.length > 1,
  items: group.items.map(item => ({ ...item, lines: [item.short.slice(0, 2), item.short.slice(2)].filter(Boolean) })),
}))

export function activeNavigation(path: string) {
  for (const group of groups) {
    const item = group.items.find(entry => path === entry.path || path.startsWith(entry.path + '/'))
    if (item) return { item, section: group.collapsible ? group.name : undefined }
  }
}

export const navKey = 'work-studio.navigation'

export function loadNavigation() {
  try {
    const saved = JSON.parse(localStorage.getItem(navKey) || '{}')
    const folded = Array.isArray(saved?.folded) ? saved.folded : []
    return {
      compact: saved?.compact !== false,
      folded: groups.filter(g => g.collapsible && folded.includes(g.id)).map(g => g.id),
    }
  } catch {
    return { compact: true, folded: [] }
  }
}
