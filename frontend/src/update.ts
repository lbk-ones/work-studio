import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import type { UpdateInfo } from '../bindings/work-studio/internal/desktop/models'
import { api, errorText } from './studio'
import { flushRecoveries } from './database/recoveryLifecycle'

type UpdateStage = 'idle' | 'checking' | 'current' | 'available' | 'downloading' | 'ready' | 'restarting'

const prereleaseKey = 'work-studio.update.include-prerelease'

export const useUpdate = defineStore('update', () => {
  const includePrerelease = ref(false)
  try { includePrerelease.value = localStorage.getItem(prereleaseKey) === 'true' }
  catch { /* Persistent browser storage is optional. */ }

  const release = ref<UpdateInfo | null>(null)
  const stage = ref<UpdateStage>('idle')
  const dialogOpen = ref(false)
  const problem = ref('')
  const busy = computed(() => stage.value === 'checking' || stage.value === 'downloading' || stage.value === 'restarting')
  const checkLocked = computed(() => busy.value || stage.value === 'ready')
  const versionLabel = computed(() => release.value
    ? `v${release.value.version}${release.value.prerelease ? '（预发布版）' : ''}`
    : '')
  const status = computed(() => {
    switch (stage.value) {
      case 'checking': return '正在检查更新…'
      case 'current': return '没有可用更新'
      case 'available': return `可用版本 ${versionLabel.value}`
      case 'downloading': return '正在下载并校验更新…'
      case 'ready': return `${versionLabel.value} 已下载，可以重试安装`
      case 'restarting': return '正在重启并安装更新…'
      default: return ''
    }
  })

  function setIncludePrerelease(enabled: boolean) {
    if (checkLocked.value || includePrerelease.value === enabled) return
    includePrerelease.value = enabled
    stage.value = 'idle'
    release.value = null
    dialogOpen.value = false
    problem.value = ''
    try { localStorage.setItem(prereleaseKey, String(enabled)) }
    catch { /* Keep the in-memory preference. */ }
  }

  async function check(showCheckError = true) {
    if (checkLocked.value) return
    stage.value = 'checking'
    release.value = null
    problem.value = ''
    try {
      release.value = await api.CheckForUpdate(includePrerelease.value)
      stage.value = release.value ? 'available' : 'current'
      dialogOpen.value = release.value !== null
    } catch (reason) {
      stage.value = 'idle'
      if (showCheckError) problem.value = errorText(reason)
    }
  }

  async function install() {
    if (stage.value !== 'available' && stage.value !== 'ready') return
    problem.value = ''
    if (stage.value === 'available') {
      stage.value = 'downloading'
      try {
        await api.DownloadUpdate()
      } catch (reason) {
        stage.value = 'idle'
        problem.value = errorText(reason)
        return
      }
    }
    stage.value = 'restarting'
    try {
      await flushRecoveries()
      await api.RestartForUpdate()
    } catch (reason) {
      stage.value = 'ready'
      problem.value = errorText(reason)
    }
  }

  return { includePrerelease, setIncludePrerelease, release, versionLabel, stage, dialogOpen, problem, busy, checkLocked, status, check, install }
})
