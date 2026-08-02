import util from './util.js';
import dataUtil from './dataUtil.js';
import { getHub } from './daemonHub.js';

export default {

    // 当前在线的 daemon 列表
    async daemonList(body, env, ctx) {
        return await getHub(env).listDaemons();
    },

    // 提交一个搬运任务：worker 落库后通过长连接下发给 daemon
    async taskSubmit(body, env, ctx) {
        const url = (body?.url || '').trim();
        if (!url) {
            return { error: '下载地址不能为空' };
        }
        let parsed;
        try {
            parsed = new URL(url);
        } catch {
            return { error: '下载地址格式不正确' };
        }
        if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
            return { error: '只支持 http/https 地址' };
        }
        return await getHub(env).submitTask({
            url,
            filename: (body?.filename || '').trim(),
            daemonId: (body?.daemonId || '').trim(),
        });
    },

    // 任务列表（含进度与下载地址）
    async taskList(body, env, ctx) {
        return await getHub(env).listTasks({ limit: body?.limit });
    },

    // 取消一个在途任务
    async taskCancel(body, env, ctx) {
        return await getHub(env).cancelTask((body?.taskId || '').trim());
    },

    // 删除任务记录。worker 不碰对象存储，桶里的文件不会跟着删
    async taskDelete(body, env, ctx) {
        return await getHub(env).deleteTask((body?.taskId || '').trim());
    },

}
