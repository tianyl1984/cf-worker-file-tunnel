import util from './util.js';
import dataUtil from './dataUtil.js';
import { getHub, TASK_TYPE } from './daemonHub.js';

// docker 镜像引用允许的字符。命令在 daemon 上是直接 exec 的、不过 shell，
// 所以这里挡的不是注入，而是「以 - 开头会被 docker 当成参数」这类歧义输入
const IMAGE_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._\-:/@]*$/;

// --platform 的取值，形如 linux/amd64、linux/arm64/v8
const PLATFORM_PATTERN = /^[a-z0-9]+\/[a-z0-9]+(\/[a-z0-9]+)?$/;

export default {

    // 当前在线的 daemon 列表
    async daemonList(body, env, ctx) {
        return await getHub(env).listDaemons();
    },

    // 提交一个搬运任务：worker 落库后通过长连接下发给 daemon。
    // type 决定 daemon 怎么把内容弄到本地，之后的上传与回报流程是共用的
    async taskSubmit(body, env, ctx) {
        const type = (body?.type || TASK_TYPE.URL).trim();
        const common = {
            type,
            filename: (body?.filename || '').trim(),
            daemonId: (body?.daemonId || '').trim(),
        };

        if (type === TASK_TYPE.DOCKER) {
            const image = (body?.image || '').trim();
            if (!image) {
                return { error: '镜像名不能为空' };
            }
            if (image.length > 512 || !IMAGE_PATTERN.test(image)) {
                return { error: '镜像名格式不正确，例如 nginx:1.27 或 ghcr.io/org/app:v1' };
            }
            const platform = (body?.platform || '').trim();
            if (platform && !PLATFORM_PATTERN.test(platform)) {
                return { error: '架构格式不正确，例如 linux/amd64' };
            }
            return await getHub(env).submitTask({ ...common, image, platform });
        }

        if (type !== TASK_TYPE.URL) {
            return { error: `不支持的任务类型: ${type}` };
        }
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
        return await getHub(env).submitTask({ ...common, url });
    },

    // 任务列表（含进度与下载地址）
    async taskList(body, env, ctx) {
        return await getHub(env).listTasks({ limit: body?.limit, cursor: body?.cursor });
    },

    // 按提交时返回的任务 ID 查询进度和下载地址
    async taskGet(body, env, ctx) {
        const taskId = body?.taskId ?? body?.id;
        if (typeof taskId !== 'string' || !taskId.trim()) {
            return { error: '请提供有效的任务 ID' };
        }
        return await getHub(env).getTask(taskId.trim());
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
