<script setup>
import api from '@/api'
import { ref, onMounted, onUnmounted } from 'vue'

// 在线列表轮询间隔
const REFRESH_INTERVAL = 10000

const daemonList = ref([])
const loaded = ref(false)
const updatedAt = ref('')
let timer = null

const fetchData = async (silent = false) => {
    let data
    try {
        data = await api.getDaemonList(silent)
    } catch (err) {
        console.error('拉取 daemon 列表失败', err)
        stopPolling()
        return
    }
    if (!data || data.error) {
        // 出错就别继续轮询了，否则会一直弹提示
        stopPolling()
        return
    }
    daemonList.value = data.list || []
    loaded.value = true
    updatedAt.value = formatTime(Date.now())
}

const startPolling = () => {
    stopPolling()
    timer = setInterval(() => fetchData(true), REFRESH_INTERVAL)
}

const stopPolling = () => {
    clearInterval(timer)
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
                <div class="toolbar-title">
                    在线 daemon
                    <span class="badge" :class="daemonList.length ? 'badge-success' : 'badge-secondary'">
                        {{ daemonList.length }}
                    </span>
                </div>
                <div class="toolbar-right">
                    <span v-if="updatedAt" class="updated-at">刷新于 {{ updatedAt }}</span>
                    <button class="btn btn-sm btn-outline" @click="refresh">刷新</button>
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
                                <th class="w-md text-center text-nowrap">最大并发</th>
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
                                <td class="text-center">{{ item.maxConcurrency || '-' }}</td>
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
</style>
