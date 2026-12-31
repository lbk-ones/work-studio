<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import type { InputInstance } from 'element-plus'
import { Pencil } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import type { Session } from './workspace'
import { db, localDatabaseID, type Profile } from './api'
import { connectionEngineName } from './connection'
import { poolFields, poolValues } from './connectionPool'
import { connectionTemplate, nativeEngine, profileEngine } from './engineTemplate'
import { scopeNames } from './dialect'
import DbEngineIcon from './DbEngineIcon.vue'

const props = defineProps<{ session: Session, agent: string }>()
const emit = defineEmits<{ close: [], saved: [profile: Profile] }>()
const profile = computed(() => props.session.profile)
const info = computed(() => props.session.connection)
const engine = computed(() => profileEngine(profile.value))
const file = computed(() => connectionTemplate(engine.value).file)
const pool = computed(() => poolValues(profile.value.pool))
const location = computed(() => profile.value.agentId === localDatabaseID ? '本机直连' : 'Agent · ' + props.agent)
const status = computed(() => props.session.expired ? '已断开' : props.session.closing ? '正在断开' : '已连接')
const limit = computed(() => info.value.pooled && !file.value ? info.value.maxConnections || pool.value.maxConnections : 1)
const scope = computed(() => scopeNames(engine.value, info.value).join(' / ') || '未指定')
const options = computed(() => Object.keys(profile.value.options ?? {}).join('、'))
const editing = ref(false)
const nameInput = ref<InputInstance>()
const saving = ref(false)
const name = ref('')
const group = ref('')
const problem = ref('')
function edit() {
  name.value = profile.value.name
  group.value = profile.value.group || ''
  editing.value = true
  void nextTick(() => nameInput.value?.focus())
}
async function save() {
  if (saving.value || !name.value.trim()) return
  problem.value = ''
  saving.value = true
  try {
    const saved = await db.rename(profile.value.id, name.value.trim(), group.value.trim())
    emit('saved', saved)
    emit('close')
  } catch (error) {
    problem.value = error instanceof Error ? error.message : String(error)
  } finally { saving.value = false }
}
</script>

<template>
  <Modal title="连接属性" :busy="saving" width="min(560px, calc(100vw - 40px))" @close="emit('close')">
    <div class="properties">
      <header>
        <DbEngineIcon :engine="engine" :size="30" />
        <div><strong>{{ profile.name }}</strong><small>{{ connectionEngineName(profile) }} · {{ location }}</small></div>
        <el-button v-if="!editing" type="primary" plain size="small" @click="edit"><Pencil :size="14" />编辑名称和分组</el-button>
      </header>
      <form v-if="editing" @submit.prevent="save">
        <label>连接名称<el-input ref="nameInput" v-model="name" aria-label="连接名称" :disabled="saving" maxlength="200" /></label>
        <label>分组<el-input v-model="group" aria-label="分组" :disabled="saving" maxlength="200" clearable placeholder="未分组" /></label>
        <p v-if="problem" role="alert" class="db-warning">{{ problem }}</p>
      </form>
      <section>
        <h3>连接配置</h3>
        <dl>
          <template v-if="!editing"><dt>分组</dt><dd>{{ profile.group || '未分组' }}</dd></template>
          <template v-if="!file">
            <dt>主机</dt><dd>{{ profile.host }}</dd>
            <dt>端口</dt><dd>{{ profile.port || '默认' }}</dd>
          </template>
          <dt>{{ file ? '数据库文件' : '默认数据库' }}</dt><dd>{{ profile.database || '未指定' }}</dd>
          <template v-if="profile.user"><dt>用户名</dt><dd>{{ profile.user }}</dd></template>
          <dt>驱动</dt><dd>{{ profile.driverId }}</dd>
          <template v-if="profile.agentId !== localDatabaseID && !nativeEngine(engine)">
            <dt>运行 JDK</dt><dd>{{ profile.jdkVersion || '自动 · 跟随 Agent' }}</dd>
          </template>
          <template v-if="!file">
            <dt>数据库 TLS</dt><dd>{{ profile.ssl ? (profile.trustedCertificate ? '已开启，指定可信证书' : '已开启') : '未开启' }}</dd>
          </template>
          <dt>生产环境保护</dt><dd>{{ profile.production ? '已开启' : '未开启' }}</dd>
          <template v-if="engine === 'redis' || engine === 'valkey'">
            <dt>连接模式</dt><dd>{{ profile.options?.redisMode === 'cluster' ? 'Cluster 集群' : profile.options?.redisMode === 'sentinel' ? 'Sentinel 哨兵' : '单机' }}</dd>
            <template v-if="profile.options?.redisMaster"><dt>主节点名称</dt><dd>{{ profile.options.redisMaster }}</dd></template>
            <template v-if="profile.options?.redisNodes"><dt>其他节点</dt><dd>{{ profile.options.redisNodes }}</dd></template>
          </template>
          <template v-else-if="options"><dt>附加参数名</dt><dd>{{ options }}</dd></template>
        </dl>
      </section>
      <section>
        <h3>当前会话</h3>
        <dl>
          <dt>连接状态</dt><dd>{{ status }} · {{ profile.readOnly || info.readOnly ? '只读模式' : '读写模式' }}</dd>
          <dt>数据库版本</dt><dd>{{ [info.product, info.version].filter(Boolean).join(' ') || '未知' }}</dd>
          <dt>当前范围</dt><dd>{{ scope }}</dd>
          <dt>事务</dt><dd>{{ session.transaction || session.independentTransaction ? '事务中' : '自动提交' }}</dd>
          <dt>连接上限</dt><dd>{{ limit }} 个</dd>
          <dt>断线恢复</dt><dd>{{ pool.disableReconnect || profile.database === ':memory:' ? '手动重连' : '自动重连' }}</dd>
        </dl>
        <details v-if="info.pooled">
          <summary>连接超时设置</summary>
          <dl>
            <template v-for="field in poolFields.slice(1)" :key="field.key">
              <template v-if="field.key !== 'idleMinutes' || limit > 1">
                <dt>{{ field.label }}</dt><dd>{{ pool[field.key] }} {{ field.unit }}</dd>
              </template>
            </template>
          </dl>
        </details>
      </section>
    </div>
    <template #footer>
      <el-button :disabled="saving" @click="emit('close')">{{ editing ? '取消' : '关闭' }}</el-button>
      <el-button v-if="editing" type="primary" :loading="saving" :disabled="!name.trim()" @click="save">保存</el-button>
    </template>
  </Modal>
</template>

<style scoped>
.properties { max-height: 60vh; overflow: auto; color: var(--text); font-size: 13px; user-select: text; overflow-wrap: anywhere; }
header { display: flex; align-items: center; gap: 12px; padding: 13px 15px; background: var(--canvas); border-radius: 8px; }
header div { flex: 1; min-width: 0; }
strong { font-size: 15px; }
small { display: block; margin-top: 4px; color: var(--muted); font-size: 12px; }
header .ep-button:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
form { display: grid; gap: 10px; padding: 14px 4px 0; }
form label { display: grid; grid-template-columns: 109px minmax(0, 1fr); align-items: center; }
section { padding: 14px 4px 0; }
section + section { border-top: 1px solid var(--line); margin-top: 14px; }
h3 { margin: 0; font-size: 13px; font-weight: 600; }
dl { display: grid; grid-template-columns: 102px minmax(0, 1fr); margin: 9px 0 0; gap: 7px; line-height: 1.5; }
dt { color: var(--muted); }
dd { margin: 0; }
summary { margin-top: 10px; color: var(--accent-dark); cursor: pointer; }
</style>
