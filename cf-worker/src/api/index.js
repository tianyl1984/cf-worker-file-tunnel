import { useLoading } from '@/composables/useLoading.js'
import { useSuccessToast } from '@/composables/useSuccessToast.js'

const BASE_URL = import.meta.env.VITE_BASE_URL || '';

async function getUser() {
    return await _doFetch('/api/user');
}

// 当前在线的 daemon 列表。silent 用于轮询刷新，不弹遮罩
async function getDaemonList(silent = false) {
    return await _doFetch('/api/daemonList', null, { toast: false, loading: !silent });
}

// 提交搬运任务。payload.type 决定 daemon 怎么取源文件：
// url 走下载，docker 走 docker pull + docker save
async function submitTask(payload) {
    return await _doFetch('/api/taskSubmit', payload);
}

// 任务列表。silent 用于轮询刷新，不弹遮罩
async function getTaskList(silent = false) {
    return await _doFetch('/api/taskList', null, { toast: false, loading: !silent });
}

async function cancelTask(taskId) {
    return await _doFetch('/api/taskCancel', { taskId });
}

async function deleteTask(taskId) {
    return await _doFetch('/api/taskDelete', { taskId });
}

function logout() {
    window.location.href = `${BASE_URL}/logout`;
}

async function _doFetch(url, body, { toast = true, loading = true } = {}) {
    const { showLoading, hideLoading } = useLoading()
    const { showToast } = useSuccessToast()

    try {
        if (loading) {
            showLoading('请求中...')
        }
        if (!body) {
            body = {}
        }
        const resp = await fetch(`${BASE_URL}${url}`, {
            method: 'POST',
            body: JSON.stringify(body)
        });

        if (resp.status === 500) {
            alert('服务异常:' + (await resp.text()));
            return
        }

        const data = await resp.json();
        _checkResp(data);

        if (!data.error && toast) {
            showToast('操作成功');
        }

        return data;
    } finally {
        if (loading) {
            hideLoading()
        }
    }
}

function _checkResp(data) {
    if (data.error) {
        if (data.error == 302) {
            window.location.href = data.location;
            return;
        }
        if (data.error == 404) {
            alert('接口不存在');
            return;
        }
        // 业务校验失败时 error 是一句人话，直接显示
        if (typeof data.error === 'string') {
            alert(data.error);
            return;
        }
        alert('未知错误:' + data.error);
    }
}

export default {
    getUser,
    getDaemonList,
    submitTask,
    getTaskList,
    cancelTask,
    deleteTask,
    logout,
}
