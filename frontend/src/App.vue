<script setup lang="ts">
import { computed, onMounted, onUnmounted, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Events } from '@wailsio/runtime'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import { Activity, CheckCircle2, ChevronRight, CircleAlert } from 'lucide-vue-next'
import { activeNavigation } from './navigation'
import AppSidebar from './components/AppSidebar.vue'
import { api, errorText, useStudio, type AgentSetupTask } from './studio'
import { useUpdate } from './update'
import { titleDoubleClick, windowState, workspaceEscape, workspaceExpanded as expanded, workspaceShortcut } from './windowControls'
import WindowControls from './components/WindowControls.vue'
import ImportDialog from './components/ImportDialog.vue'
import RunDialog from './components/RunDialog.vue'
import Modal from './components/Modal.vue'
import UpdateDialog from './components/UpdateDialog.vue'
import TerminalSessionBar from './components/TerminalSessionBar.vue'
import ClientSignature from './components/ClientSignature.vue'
import { useTerminalNavigation, useTerminalWorkspace } from './terminalWorkspace'

const store = useStudio()
const update = useUpdate()
const route = useRoute()
const terminals = useTerminalWorkspace()
const { cycle } = useTerminalNavigation(useRouter())
watch(() => route.path, path => {
  if (path !== '/ssh-shell' && path !== '/agent-shell') terminals.expanded = false
})

function terminalShortcut(event: KeyboardEvent) {
  if (!event.ctrlKey || !event.shiftKey || event.metaKey || event.altKey || event.isComposing) return
  if (route.path !== '/ssh-shell' && route.path !== '/agent-shell') return
  const toggle = event.key === 'Enter' && (terminals.expanded || (terminals.current && terminals.current.kind !== 'files'))
  const switchTab = terminals.expanded && (event.key === 'PageUp' || event.key === 'PageDown')
  if (!toggle && !switchTab) return
  // Handle terminal shortcuts before xterm or a command form consumes them.
  event.stopPropagation()
  event.preventDefault()
  if (event.repeat) return
  if (toggle) terminals.expanded = !terminals.expanded
  else void cycle(event.key === 'PageUp' ? -1 : 1)
}
const explicitQuit = computed(() => store.closeRequest === 'quit')
const emptyValues = [undefined, null]
const mac = computed(() => store.info ? store.info.platform === 'darwin' : /Mac/.test(navigator.userAgent))
const closeToTray = computed(() => store.info?.tray && !store.info.quitOnClose)
const active = computed(() => activeNavigation(route.path))
const embeddedTitlebar = computed(() => route.meta.embeddedTitlebar === true)
watch(expanded, windowState)

let refreshTimer: ReturnType<typeof setTimeout>
const off: (() => void)[] = []
onMounted(() => {
  windowState()
  window.addEventListener('resize', windowState)
  window.addEventListener('focus', windowState)
  window.addEventListener('keydown', workspaceShortcut, true)
  window.addEventListener('keydown', workspaceEscape)
  off.push(Events.On('studio:changed', () => {
    clearTimeout(refreshTimer)
    refreshTimer = setTimeout(() => { void store.refresh() }, 150)
  }))
  off.push(Events.On('studio:close-request', () => { store.closeRequest ??= 'window' }))
  off.push(Events.On('agent:setup', ({ data }) => {
    const task = data as AgentSetupTask
    if (route.path === '/agents' || !task) return
    const messages: Record<string, string> = {
      WAITING: '请在「节点管理」核对 SSH 主机指纹',
      UNREACHABLE: '节点已登记，连接测试未通过，请在「节点管理」查看原因',
      FAILED: '接入失败，请在「节点管理」查看详情',
      SUCCEEDED: '节点已添加',
    }
    if (messages[task.status]) store.tell(task.name + ' · ' + messages[task.status])
  }))
  void api.Info().then(info => {
    store.info = info
    if (info.updatesEnabled && update.stage === 'idle') void update.check(false)
  }).catch(error => { store.error = errorText(error) })
  void store.refresh()
})
onUnmounted(() => {
  for (const unsubscribe of off) unsubscribe()
  window.removeEventListener('resize', windowState)
  window.removeEventListener('focus', windowState)
  window.removeEventListener('keydown', workspaceShortcut, true)
  window.removeEventListener('keydown', workspaceEscape)
  clearTimeout(refreshTimer)
})

async function quit(action: 'tray' | 'exit' | 'quit') {
  try {
    await api.Quit(action)
    store.closeRequest = undefined
  } catch (reason) {
    store.tell(errorText(reason))
  }
}
</script>

<template>
  <el-config-provider namespace="ep" :locale="zhCn" :empty-values="emptyValues">
    <div class="desktop" :class="{ 'platform-mac': mac, 'terminal-expanded': terminals.expanded, 'workspace-expanded': expanded }">
      <header v-if="!expanded || !embeddedTitlebar" class="titlebar" @dblclick="!mac && titleDoubleClick($event)">
        <div v-if="!mac && terminals.expanded && !expanded" class="title-brand">
          <img src="/mark.svg" alt=""><span>Work Studio</span>
        </div>
        <div class="title-drag">
          <span v-if="mac" class="mac-title">Work Studio</span>
          <div v-else class="breadcrumb">
            <template v-if="active?.section"><span>{{ active.section }}</span><ChevronRight :size="12" /></template>
            <strong>{{ route.meta.title }}</strong>
          </div>
        </div>
        <WindowControls :mac="mac" :hide-expand="embeddedTitlebar" />
      </header>

      <div class="workspace">
        <AppSidebar :path="route.path" :running="store.overview?.running" :concealed="terminals.expanded || expanded" />
        <main class="main-area" @keydown.capture="terminalShortcut">
          <TerminalSessionBar v-if="terminals.expanded" />
          <div v-if="store.error" class="inline-error app-error" role="alert"><CircleAlert :size="17" />{{ store.error }}<el-button type="primary" text @click="store.refresh()">重试</el-button></div>
          <RouterView v-slot="{ Component }">
            <KeepAlive include="AgentShell,SshShell,AgentDatabase">
              <component :is="Component" :key="route.path === '/database' ? 'local-database' : undefined" />
            </KeepAlive>
          </RouterView>
        </main>
      </div>

      <footer class="statusbar">
        <div v-if="!terminals.expanded"><span class="online-dot" :class="{ unavailable: !store.overview }"></span>{{ store.overview ? '本地引擎就绪' : '连接本地引擎' }}</div>
        <div>
          <template v-if="!terminals.expanded">
            <Activity :size="13" />运行中 {{ store.overview?.running ?? 0 }}<span class="status-divider"></span>排队 {{ store.overview?.queued ?? 0 }}<span class="status-divider"></span>
          </template>
          <ClientSignature />
        </div>
      </footer>
    </div>

    <Transition><div v-if="store.notice" class="toast" role="status"><CheckCircle2 :size="18" />{{ store.notice }}</div></Transition>
    <ImportDialog v-if="store.importOpen" />
    <RunDialog v-if="store.runRequest" />
    <UpdateDialog />
    <Modal v-if="store.closeRequest" :title="explicitQuit ? '退出 Work Studio' : '仍有任务在运行'" @close="store.closeRequest = undefined">
      <p v-if="closeToTray && !explicitQuit" class="muted">隐藏到托盘后，构建、工具安装和远程会话会继续运行。</p>
      <template v-else>
        <p>未保存的 SQL 脚本（含已关闭的草稿）将丢失，未提交的事务可能回滚。</p>
        <p class="muted">退出会取消本机构建和工具安装，停止白名单命令，并断开终端、文件传输和数据库会话。远程构建会继续执行，Agent 重连后会同步日志与状态。</p>
      </template>
      <div class="dialog-actions">
        <el-button @click="store.closeRequest = undefined">返回</el-button>
        <el-button v-if="store.info?.tray" :type="closeToTray && !explicitQuit ? 'primary' : 'default'" @click="quit('tray')">隐藏到托盘</el-button>
        <el-button v-if="explicitQuit" type="danger" @click="quit('quit')">退出程序</el-button>
        <el-button v-else-if="!closeToTray" type="danger" plain @click="quit('exit')">取消任务并退出</el-button>
      </div>
    </Modal>
  </el-config-provider>
</template>
