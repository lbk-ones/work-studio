<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, shallowRef, watch } from 'vue'
import { Browser } from '@wailsio/runtime'
import Modal from './Modal.vue'
import { api, errorText } from '../studio'
import { agentDownloadURL, agentReleaseOptions, releasesPage, releaseTag, type AgentRelease } from '../releases'

const props = defineProps<{ platform?: string; arch?: string }>()
const emit = defineEmits<{ close: [] }>()

const platforms = [
  { value: 'windows', label: 'Windows' },
  { value: 'linux', label: 'Linux' },
  { value: 'darwin', label: 'macOS' },
]

const platform = ref(platforms.find(item => item.value === props.platform)?.value ?? 'linux')
const arch = ref(props.arch === 'arm64' ? 'arm64' : 'amd64')
const version = ref('latest')
const includePrerelease = ref(false)
const releases = shallowRef<AgentRelease[]>([])
const loading = ref(true)
const loadFailed = ref(false)
const openProblem = ref('')
let request: ReturnType<typeof api.AgentReleases> | undefined

const options = computed(() => agentReleaseOptions(releases.value, platform.value, arch.value, includePrerelease.value))
const label = (item: AgentRelease) => item.tag + (item.prerelease ? ' · 预发布版' : ' · 正式版')
const latestLabel = computed(() => {
  if (!includePrerelease.value) return '最新版（正式版）'
  if (options.value.length) return '最新版（' + label(options.value[0]) + '）'
  return loading.value ? '最新版（读取中…）' : '最新版（暂不可用）'
})
const selectionProblem = computed(() => {
  if (version.value === 'latest') {
    return includePrerelease.value && !loading.value && !loadFailed.value && !options.value.length
      ? '近期版本中没有适用于此系统和架构的 Agent 程序。' : ''
  }
  const tag = releaseTag(version.value)
  if (!tag) return '请输入有效版本号，如 v1.0.32。'
  // A manual tag outside the recent list remains valid. A known but filtered
  // choice must not silently become a different download when options change.
  const selected = releases.value.find(item => item.tag === tag)
  if (selected?.prerelease && !includePrerelease.value) return tag + ' 是预发布版，请勾选「包含预发布版」或选择其他版本。'
  if (selected && !options.value.includes(selected)) return tag + ' 尚未提供此系统和架构的 Agent 程序，请更换版本或目标平台。'
  return ''
})
const downloadURL = computed(() => {
  if (selectionProblem.value) return ''
  const latest = version.value === 'latest'
  if (loading.value && (!latest || includePrerelease.value)) return ''
  const target = latest && includePrerelease.value ? options.value[0]?.tag ?? '' : version.value
  return agentDownloadURL(target, platform.value, arch.value)
})
watch([version, platform, arch, includePrerelease], () => { openProblem.value = '' })

async function loadReleases() {
  loading.value = true
  loadFailed.value = false
  const pending = api.AgentReleases()
  request = pending
  try {
    const items = await pending
    if (request === pending) releases.value = items ?? []
  } catch {
    if (request === pending) loadFailed.value = true
  } finally {
    if (request === pending) {
      request = undefined
      loading.value = false
    }
  }
}

async function openGitHub(url: string) {
  if (!url) return
  openProblem.value = ''
  try {
    await Browser.OpenURL(url)
  } catch (reason) {
    openProblem.value = errorText(reason)
  }
}

onMounted(loadReleases)
onUnmounted(() => {
  void request?.cancel().catch(() => {})
  request = undefined
})
</script>

<template>
  <Modal title="下载 Agent 程序" @close="emit('close')">
    <el-form label-position="top" class="form-stack" @submit.prevent="openGitHub(downloadURL)">
      <div class="form-grid">
        <el-form-item label="目标系统">
          <el-select v-model="platform" aria-label="目标系统">
            <el-option v-for="item in platforms" :key="item.value" :value="item.value" :label="item.label" />
          </el-select>
        </el-form-item>
        <el-form-item label="CPU 架构">
          <el-select v-model="arch" aria-label="CPU 架构">
            <el-option value="amd64" label="x64 (AMD64)" />
            <el-option value="arm64" label="ARM64" />
          </el-select>
        </el-form-item>
      </div>
      <el-form-item label="版本">
        <el-select v-model="version" aria-label="Agent 版本" filterable allow-create default-first-option>
          <el-option value="latest" :label="latestLabel" :disabled="includePrerelease && !options.length" />
          <el-option v-for="item in options" :key="item.tag" :value="item.tag" :label="label(item)" />
        </el-select>
        <small>只列出已提供目标平台程序的近期版本，也可输入历史版本号，如 v1.0.32。</small>
      </el-form-item>
      <el-checkbox v-model="includePrerelease">包含预发布版</el-checkbox>
      <div v-if="loadFailed" class="inline-error" role="alert">
        未能读取近期版本。{{ includePrerelease ? '可取消勾选以下载最新正式版，或输入历史版本号。' : '仍可下载最新正式版或输入历史版本号。' }}
        <el-button text @click="loadReleases">重试</el-button>
      </div>
      <small v-else-if="loading" role="status">正在读取近期版本…</small>
      <small v-if="downloadURL" role="status">{{ downloadURL.split('/').at(-1) }}</small>
      <small v-else-if="selectionProblem" role="alert" class="inline-error">{{ selectionProblem }}</small>
      <div v-if="openProblem" class="inline-error" role="alert">{{ openProblem }}</div>
      <div class="dialog-actions">
        <el-button @click="openGitHub(releasesPage)">查看 GitHub 发布</el-button>
        <el-button type="primary" native-type="submit" :disabled="!downloadURL">从 GitHub 下载</el-button>
      </div>
    </el-form>
  </Modal>
</template>
