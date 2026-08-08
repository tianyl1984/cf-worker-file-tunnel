<script setup>
import api from '@/api'
import { ref, computed, onMounted, onUnmounted, watch } from 'vue'
import { useConfirm } from '@/composables/useConfirm.js'

// 任务类型。值与 daemon 上报的能力标识同名，用来判断哪个 daemon 接得住
const TASK_TYPES = [
    { value: 'url', label: '文件地址', short: '文件' },
    { value: 'docker', label: 'docker 镜像', short: '镜像' },
]

// docker 镜像可选的架构，留空表示跟随 daemon 所在机器
const PLATFORMS = ['linux/amd64', 'linux/arm64', 'linux/arm/v7', 'linux/386', 'linux/ppc64le', 'linux/s390x']

// 有任务在跑时刷得勤一点，闲着时慢一点
const REFRESH_INTERVAL_ACTIVE = 2000
const REFRESH_INTERVAL_IDLE = 10000

// 未结束的状态，决定「能不能取消」和轮询快慢
const ACTIVE_STATUS = ['queued', 'dispatched', 'running']

const STATUS_TEXT = {
    queued: '排队中',
    dispatched: '已下发',
    running: '传输中',
    success: '已完成',
    failed: '失败',
    canceled: '已取消',
}

const STATUS_BADGE = {
    queued: 'badge-secondary',
    dispatched: 'badge-primary',
    running: 'badge-primary',
    success: 'badge-success',
    failed: 'badge-danger',
    canceled: 'badge-secondary',
}

const STAGE_TEXT = {
    download: '下载中',
    upload: '上传中',
    pull: '拉取镜像',
    save: '导出镜像',
}

const { showConfirm } = useConfirm()

const daemonList = ref([])
const taskList = ref([])
const loaded = ref(false)
const updatedAt = ref('')
let timer = null

// 提交表单
const form = ref({ type: 'url', url: '', image: '', platform: '', filename: '', daemonId: '' })
const submitting = ref(false)

const hasActiveTask = computed(() => taskList.value.some(t => ACTIVE_STATUS.includes(t.status)))

// 老版本 daemon 不上报能力，按「只会下载文件」处理
const capsOf = (daemon) => (daemon.capabilities?.length ? daemon.capabilities : ['url'])

// 只有装了 docker 的 daemon 才会上报 docker 能力，不能接的别放进下拉框
const availableDaemons = computed(() => daemonList.value.filter(d => capsOf(d).includes(form.value.type)))

// 切换任务类型后，原来选中的 daemon 可能接不住了，退回自动选择
watch(availableDaemons, (list) => {
    if (form.value.daemonId && !list.some(d => d.daemonId === form.value.daemonId)) {
        form.value.daemonId = ''
    }
})

const typeLabel = (type) => TASK_TYPES.find(t => t.value === type)?.short || type

// 任务的来源，docker 任务是镜像引用，其余是源地址
const sourceOf = (task) => {
    if (task.type !== 'docker') {
        return task.url
    }
    return task.platform ? `${task.image} (${task.platform})` : task.image
}

const fetchData = async (silent = false) => {
    let daemonData, taskData
    try {
        [daemonData, taskData] = await Promise.all([
            api.getDaemonList(silent),
            api.getTaskList(silent),
        ])
    } catch (err) {
        console.error('拉取数据失败', err)
        stopPolling()
        return
    }
    if (!daemonData || daemonData.error || !taskData || taskData.error) {
        // 出错就别继续轮询了，否则会一直弹提示
        stopPolling()
        return
    }
    daemonList.value = daemonData.list || []
    taskList.value = taskData.list || []
    loaded.value = true
    updatedAt.value = formatTime(Date.now())
}

// 用 setTimeout 而不是 setInterval：间隔要随「有没有在途任务」变化
const startPolling = () => {
    stopPolling()
    const tick = async () => {
        await fetchData(true)
        if (!loaded.value) {
            return
        }
        timer = setTimeout(tick, hasActiveTask.value ? REFRESH_INTERVAL_ACTIVE : REFRESH_INTERVAL_IDLE)
    }
    timer = setTimeout(tick, hasActiveTask.value ? REFRESH_INTERVAL_ACTIVE : REFRESH_INTERVAL_IDLE)
}

const stopPolling = () => {
    clearTimeout(timer)
    timer = null
}

// 手动刷新，顺带把出错停掉的轮询重新拉起来
const refresh = async () => {
    await fetchData()
    if (loaded.value) {
        startPolling()
    }
}

onMounted(refresh)
onUnmounted(stopPolling)

const submit = async () => {
    const isDocker = form.value.type === 'docker'
    const url = form.value.url.trim()
    const image = form.value.image.trim()
    if (isDocker ? !image : !url) {
        alert(isDocker ? '请填写镜像名' : '请填写下载地址')
        return
    }
    submitting.value = true
    let data
    try {
        data = await api.submitTask({
            type: form.value.type,
            url: isDocker ? '' : url,
            image: isDocker ? image : '',
            platform: isDocker ? form.value.platform.trim() : '',
            filename: form.value.filename.trim(),
            daemonId: form.value.daemonId,
        })
    } finally {
        submitting.value = false
    }
    if (!data || data.error) {
        return
    }
    form.value.url = ''
    form.value.image = ''
    form.value.filename = ''
    await refresh()
}

const cancel = async (task) => {
    const data = await api.cancelTask(task.id)
    if (data && !data.error) {
        await refresh()
    }
}

const remove = (task) => {
    showConfirm(async () => {
        const data = await api.deleteTask(task.id)
        if (data && !data.error) {
            await refresh()
        }
    })
}

const isActive = (task) => ACTIVE_STATUS.includes(task.status)

// 进度百分比。源站没给 Content-Length 时 total 为 0，只能显示已传字节数
const percentOf = (task) => {
    if (task.status === 'success') {
        return 100
    }
    if (!task.total) {
        return 0
    }
    return Math.min(100, Math.floor(task.transferred * 100 / task.total))
}

const progressText = (task) => {
    if (task.status === 'success') {
        return formatSize(task.size)
    }
    if (!isActive(task)) {
        return '-'
    }
    if (task.status !== 'running') {
        return STATUS_TEXT[task.status]
    }
    const stage = STAGE_TEXT[task.stage] || '传输中'
    if (!task.total) {
        // docker 29 起 pull 的输出不带字节数了，这时只有 detail（「已拉取 3/7 层」）能说明还在动
        if (task.detail) {
            return `${stage} ${task.detail}`
        }
        return task.transferred ? `${stage} ${formatSize(task.transferred)}` : stage
    }
    return `${stage} ${percentOf(task)}% (${formatSize(task.transferred)} / ${formatSize(task.total)})`
}

const formatSize = (bytes) => {
    if (!bytes) {
        return '0 B'
    }
    const units = ['B', 'KB', 'MB', 'GB', 'TB']
    let n = bytes
    let i = 0
    while (n >= 1024 && i < units.length - 1) {
        n /= 1024
        i++
    }
    return `${i === 0 ? n : n.toFixed(1)} ${units[i]}`
}

// 时间戳（毫秒）转本地时间
const formatTime = (ts) => {
    if (!ts) {
        return '-'
    }
    const d = new Date(ts)
    const pad = n => String(n).padStart(2, '0')
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

// 毫秒转「1天2小时3分」这种可读时长
const formatDuration = (ms) => {
    const total = Math.max(0, Math.floor(ms / 1000))
    const day = Math.floor(total / 86400)
    const hour = Math.floor((total % 86400) / 3600)
    const minute = Math.floor((total % 3600) / 60)
    const second = total % 60
    if (day > 0) {
        return `${day}天${hour}小时`
    }
    if (hour > 0) {
        return `${hour}小时${minute}分`
    }
    if (minute > 0) {
        return `${minute}分${second}秒`
    }
    return `${second}秒`
}
</script>

<template>
    <div class="container">
        <h1 class="header">文件搬运通道</h1>

        <div class="card">
            <div class="card-header toolbar">
                <div class="toolbar-title">新建搬运</div>
            </div>
            <div class="card-body">
                <div class="form-group">
                    <div class="type-switch">
                        <button v-for="opt in TASK_TYPES" :key="opt.value" class="btn btn-sm"
                            :class="form.type === opt.value ? 'btn-primary' : 'btn-outline'"
                            @click="form.type = opt.value">{{ opt.label }}</button>
                    </div>
                </div>

                <div v-if="form.type === 'url'" class="form-group">
                    <label class="form-label required">源文件地址</label>
                    <input class="form-input" v-model="form.url" placeholder="https://example.com/movie.mp4"
                        @keyup.enter="submit" />
                    <div class="form-help-text">daemon 会在外网服务器上下载这个地址，再转存到 R2，之后你就能直接下载了</div>
                </div>
                <template v-else>
                    <div class="form-group">
                        <label class="form-label required">镜像名</label>
                        <input class="form-input" v-model="form.image" placeholder="nginx:1.27 或 ghcr.io/org/app:v1"
                            @keyup.enter="submit" />
                        <div class="form-help-text">daemon 会在外网服务器上 docker pull 拉取镜像，再 docker save 导出成 tar 上传</div>
                    </div>
                    <div class="form-group">
                        <label class="form-label">架构</label>
                        <!-- form-select 只是加箭头的修饰类，边框圆角在 form-input 上，两个要一起用 -->
                        <select class="form-input form-select" v-model="form.platform">
                            <option value="">跟随 daemon 所在机器</option>
                            <option v-for="item in PLATFORMS" :key="item" :value="item">{{ item }}</option>
                        </select>
                    </div>
                </template>

                <div class="form-row">
                    <div class="form-col form-group">
                        <label class="form-label">文件名</label>
                        <input class="form-input" v-model="form.filename"
                            :placeholder="form.type === 'docker' ? '留空则用 <镜像>_<标签>.tar' : '留空则从地址推断'" />
                    </div>
                    <div class="form-col form-group">
                        <label class="form-label">指定 daemon</label>
                        <!-- form-select 只是加箭头的修饰类，边框圆角在 form-input 上，两个要一起用 -->
                        <select class="form-input form-select" v-model="form.daemonId">
                            <option value="">自动选择（在途任务最少的）</option>
                            <!-- 只列接得住当前任务类型的 daemon -->
                            <option v-for="item in availableDaemons" :key="item.daemonId" :value="item.daemonId">
                                {{ item.daemonId }}
                            </option>
                        </select>
                    </div>
                </div>
                <button class="btn btn-primary" :disabled="submitting" @click="submit">提交任务</button>
            </div>
        </div>

        <div class="card">
            <div class="card-header toolbar">
                <div class="toolbar-title">
                    搬运任务
                    <span class="badge badge-secondary">{{ taskList.length }}</span>
                </div>
                <div class="toolbar-right">
                    <span v-if="updatedAt" class="updated-at">刷新于 {{ updatedAt }}</span>
                    <button class="btn btn-sm btn-outline" @click="refresh">刷新</button>
                </div>
            </div>
            <div class="card-body">
                <div v-if="!taskList.length" class="empty">
                    {{ loaded ? '还没有任务' : '加载中...' }}
                </div>
                <div v-else class="table-responsive">
                    <table class="table">
                        <thead>
                            <tr>
                                <th>文件</th>
                                <th class="w-md">状态</th>
                                <th class="min-w-xl">进度</th>
                                <th class="w-md">daemon</th>
                                <th class="w-xl">提交时间</th>
                                <th class="w-xl text-center">操作</th>
                            </tr>
                        </thead>
                        <tbody>
                            <tr v-for="task in taskList" :key="task.id">
                                <td class="task-column">
                                    <div class="filename">
                                        <span v-if="task.type === 'docker'" class="badge badge-secondary type-tag">
                                            {{ typeLabel(task.type) }}
                                        </span>
                                        {{ task.filename || '(待定)' }}
                                    </div>
                                    <div class="source" :title="sourceOf(task)">{{ sourceOf(task) }}</div>
                                    <div v-if="task.downloadUrl" class="source" :title="task.downloadUrl">
                                        {{ task.downloadUrl }}
                                    </div>
                                    <div v-if="task.error" class="error-msg" :title="task.error">{{ task.error }}</div>
                                </td>
                                <td>
                                    <span class="badge" :class="STATUS_BADGE[task.status]">
                                        {{ STATUS_TEXT[task.status] || task.status }}
                                    </span>
                                </td>
                                <td>
                                    <div class="progress">
                                        <div class="progress-bar" :class="{
                                            'is-failed': task.status === 'failed',
                                            'is-done': task.status === 'success',
                                        }" :style="{ width: percentOf(task) + '%' }"></div>
                                    </div>
                                    <div class="progress-text">{{ progressText(task) }}</div>
                                </td>
                                <td>{{ task.daemonId || '-' }}</td>
                                <td class="text-nowrap">{{ formatTime(task.createdAt) }}</td>
                                <td class="text-center text-nowrap">
                                    <!-- 下载地址直指 R2 的公开域名，流量不经过 worker -->
                                    <a v-if="task.downloadUrl" class="btn btn-sm btn-success" :href="task.downloadUrl"
                                        target="_blank" rel="noopener">下载</a>
                                    <button v-if="isActive(task)" class="btn btn-sm btn-outline"
                                        @click="cancel(task)">取消</button>
                                    <button class="btn btn-sm btn-ghost" @click="remove(task)">删除</button>
                                </td>
                            </tr>
                        </tbody>
                    </table>
                </div>
            </div>
        </div>

        <div class="card">
            <div class="card-header toolbar">
                <div class="toolbar-title">
                    在线 daemon
                    <span class="badge" :class="daemonList.length ? 'badge-success' : 'badge-secondary'">
                        {{ daemonList.length }}
                    </span>
                </div>
            </div>
            <div class="card-body">
                <div v-if="!daemonList.length" class="empty">
                    {{ loaded ? '当前没有 daemon 在线' : '加载中...' }}
                </div>
                <div v-else class="table-responsive">
                    <table class="table">
                        <thead>
                            <tr>
                                <th>daemon</th>
                                <th class="w-md">版本</th>
                                <th class="w-md text-nowrap">能接的任务</th>
                                <th class="w-md text-center text-nowrap">最大并发</th>
                                <th class="w-md text-center text-nowrap">在途任务</th>
                                <th class="w-xl">连接时间</th>
                                <th class="w-md">已连接</th>
                            </tr>
                        </thead>
                        <tbody>
                            <tr v-for="item in daemonList" :key="item.daemonId">
                                <td>
                                    <span class="dot"></span>
                                    {{ item.daemonId }}
                                </td>
                                <td>{{ item.version || '-' }}</td>
                                <td class="text-nowrap">{{ capsOf(item).map(typeLabel).join(' / ') }}</td>
                                <td class="text-center">{{ item.maxConcurrency || '-' }}</td>
                                <td class="text-center">{{ item.activeTasks || 0 }}</td>
                                <td class="text-nowrap">{{ formatTime(item.connectedAt) }}</td>
                                <td class="text-nowrap">{{ formatDuration(item.uptimeMs) }}</td>
                            </tr>
                        </tbody>
                    </table>
                </div>
            </div>
        </div>
    </div>
</template>

<style scoped>
.container {
    padding-top: var(--spacing-8);
    padding-bottom: var(--spacing-8);
}

.header {
    margin-bottom: var(--spacing-8);
}

.card {
    margin-bottom: var(--spacing-6);
}

.toolbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--spacing-4);
}

.toolbar-title {
    font-size: 16px;
    font-weight: 600;
    color: var(--color-gray-900);
}

.toolbar-title .badge {
    margin-left: var(--spacing-2);
}

.toolbar-right {
    display: flex;
    align-items: center;
    gap: var(--spacing-3);
}

.updated-at {
    font-size: 12px;
    color: var(--color-gray-500);
}

.empty {
    padding: var(--spacing-8) 0;
    text-align: center;
    color: var(--color-gray-500);
}

.dot {
    display: inline-block;
    width: 8px;
    height: 8px;
    margin-right: var(--spacing-2);
    border-radius: var(--radius-full);
    background-color: var(--color-success);
}

.type-switch {
    display: flex;
    gap: var(--spacing-2);
}

.filename {
    font-weight: 500;
    color: var(--color-gray-900);
    word-break: break-all;
}

.type-tag {
    margin-right: var(--spacing-2);
    font-weight: 400;
}

.source {
    margin-top: var(--spacing-1);
    font-size: 12px;
    color: var(--color-gray-500);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    max-width: 360px;
}

.error-msg {
    margin-top: var(--spacing-1);
    font-size: 12px;
    color: var(--color-danger);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    max-width: 360px;
}

.progress {
    height: 6px;
    border-radius: var(--radius-full);
    background-color: var(--color-gray-200);
    overflow: hidden;
}

.progress-bar {
    height: 100%;
    width: 0;
    border-radius: var(--radius-full);
    background-color: var(--color-primary);
    transition: width var(--transition-normal);
}

.progress-bar.is-done {
    background-color: var(--color-success);
}

.progress-bar.is-failed {
    background-color: var(--color-danger);
}

.progress-text {
    margin-top: var(--spacing-1);
    font-size: 12px;
    color: var(--color-gray-500);
    white-space: nowrap;
}

td .btn+.btn,
td .btn+a.btn,
td a.btn+.btn {
    margin-left: var(--spacing-2);
}
</style>
