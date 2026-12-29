import { Activity, Box, Braces, Cpu, Database, DatabaseZap, FolderGit2, GitFork, KeyRound,
  LayoutDashboard, MonitorCheck, Package, Server, SquareTerminal, Terminal } from 'lucide-vue-next'

export const groups = [
  { id: 'cicd', name: 'CI/CD', items: [
    { path: '/', name: '工作台', short: '总览', icon: LayoutDashboard },
    { path: '/projects', name: '项目管理', icon: FolderGit2 },
    { path: '/pipelines', name: '流水线', short: '流程编排', icon: GitFork },
    { path: '/executions', name: '执行中心', icon: Activity },
    { path: '/artifacts', name: '制品管理', icon: Package },
    { path: '/parameters', name: '参数和变量', short: '参数变量', icon: Braces },
    { path: '/components', name: '组件库', short: '组件', icon: Box },
    { path: '/tools', name: '工具链', short: '工具', icon: Cpu },
  ] },
  { id: 'credentials', name: '凭证管理', items: [
    { path: '/credentials', name: '凭证管理', icon: KeyRound },
  ] },
  { id: 'database', name: '数据库', items: [
    { path: '/database', name: '本地数据库', short: '本机直连', icon: Database },
    { path: '/agent-database', name: 'Agent 数据库', short: '节点中转', icon: DatabaseZap },
  ] },
  { id: 'remote', name: '远程运维', items: [
    { path: '/agents', name: '远程 Agent', short: '节点管理', icon: Server },
    { path: '/agent-monitor', name: '主机监控', icon: MonitorCheck },
    { path: '/agent-shell', name: 'Agent Shell', short: '节点终端', icon: Terminal },
    { path: '/ssh-shell', name: 'SSH 终端', short: '直连终端', icon: SquareTerminal },
  ] },
].map(group => ({
  ...group, collapsible: group.items.length > 1,
  items: group.items.map(item => {
    const label = ('short' in item && item.short) || item.name
    return { ...item, lines: [label.slice(0, 2), label.slice(2)].filter(Boolean) }
  }),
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
