import { DurableObject } from 'cloudflare:workers';

/**
 * DaemonHub 持有所有 daemon 的 WebSocket 长连接，并保存所有搬运任务的状态。
 *
 * 全局只有一个实例（idFromName(HUB_NAME)），所以「当前在线的 daemon」就等于
 * 这个实例上还活着的连接集合，不需要额外的心跳表或 KV 记录。
 *
 * 用的是 hibernation API（ctx.acceptWebSocket）：连接空闲时 DO 可以从内存换出，
 * 不产生计费时长；协议层的 ping/pong 由 runtime 自动处理，不会把 DO 唤醒。
 * 每条连接的 daemon 信息挂在 attachment 上，换出再换入后仍然读得到。
 *
 * 任务状态存 DO 自带的 SQLite，而不是 KV：
 * 进度上报很频繁，KV 单键 1 次/秒的写入限制扛不住；而任务下发与回报本来就都要经过这个 DO，
 * 状态放在这里天然串行，不会有并发写冲突。
 *
 * 注意：worker 不碰对象存储。下载地址是 daemon 上传完成后自己拼好、随 result 一起回报的，
 * 这里只负责存下来给前端展示，用户点击后直接从桶的公开地址下载，流量不经过 worker。
 */

/** 全局唯一 hub 实例的名字。 */
const HUB_NAME = 'hub';

/** 同名 daemon 重连时踢掉旧连接用的 close code（4000+ 是应用自定义区间）。 */
const CLOSE_REPLACED = 4000;

/**
 * 任务状态流转：
 *   queued -> dispatched -> running -> success / failed
 * 任意非终态都可以转成 canceled。
 */
const STATUS = {
    // 已提交，但当时没有可用 daemon，等 daemon 上线后补发
    QUEUED: 'queued',
    // 已下发给 daemon，还没收到进度
    DISPATCHED: 'dispatched',
    // daemon 正在下载或上传
    RUNNING: 'running',
    SUCCESS: 'success',
    FAILED: 'failed',
    CANCELED: 'canceled',
};

/** 未结束的状态，用于判断能否取消、以及统计 daemon 负载。 */
const ACTIVE_STATUS = [STATUS.QUEUED, STATUS.DISPATCHED, STATUS.RUNNING];

/** 任务列表默认返回条数。 */
const DEFAULT_LIMIT = 50;

export class DaemonHub extends DurableObject {

    constructor(ctx, env) {
        super(ctx, env);
        // 构造函数在每次换入时都会执行，建表语句必须是幂等的。
        this.sql = ctx.storage.sql;
        this.sql.exec(`CREATE TABLE IF NOT EXISTS tasks (
            id TEXT PRIMARY KEY,
            url TEXT NOT NULL,
            filename TEXT NOT NULL DEFAULT '',
            status TEXT NOT NULL,
            daemon_id TEXT NOT NULL DEFAULT '',
            stage TEXT NOT NULL DEFAULT '',
            transferred INTEGER NOT NULL DEFAULT 0,
            total INTEGER NOT NULL DEFAULT 0,
            download_url TEXT NOT NULL DEFAULT '',
            object_key TEXT NOT NULL DEFAULT '',
            size INTEGER NOT NULL DEFAULT 0,
            content_type TEXT NOT NULL DEFAULT '',
            error TEXT NOT NULL DEFAULT '',
            elapsed_ms INTEGER NOT NULL DEFAULT 0,
            created_at INTEGER NOT NULL,
            updated_at INTEGER NOT NULL
        )`);
        this.sql.exec(`CREATE INDEX IF NOT EXISTS idx_tasks_created_at ON tasks (created_at DESC)`);
    }

    /**
     * 只处理 daemon 的 WebSocket 升级请求，其余走 RPC 方法。
     */
    async fetch(request) {
        const upgrade = request.headers.get('Upgrade');
        if (!upgrade || upgrade.toLowerCase() !== 'websocket') {
            return new Response('expected websocket', { status: 426 });
        }
        const [client, server] = Object.values(new WebSocketPair());
        this.ctx.acceptWebSocket(server);
        // 收到 hello 之前还不知道对面是谁，先占个位，此时不计入在线列表。
        const now = Date.now();
        _setMeta(server, {
            daemonId: '',
            version: '',
            maxConcurrency: 0,
            connectedAt: now,
            lastSeen: now,
        });
        return new Response(null, { status: 101, webSocket: client });
    }

    /**
     * listDaemons 返回当前在线的 daemon 列表（已完成 hello 握手的连接）。
     * 由 service.daemonList 通过 RPC 调用。
     */
    listDaemons() {
        const now = Date.now();
        const load = this._daemonLoad();
        const list = [];
        for (const ws of this.ctx.getWebSockets()) {
            const meta = _getMeta(ws);
            // 连上但还没上报身份的，不算在线
            if (!meta || !meta.daemonId) {
                continue;
            }
            list.push({
                daemonId: meta.daemonId,
                version: meta.version,
                maxConcurrency: meta.maxConcurrency,
                connectedAt: meta.connectedAt,
                lastSeen: meta.lastSeen,
                uptimeMs: now - meta.connectedAt,
                activeTasks: load.get(meta.daemonId) ?? 0,
            });
        }
        list.sort((a, b) => a.daemonId.localeCompare(b.daemonId));
        return { list, serverTime: now };
    }

    /**
     * submitTask 落库一个新任务并尝试立刻下发。
     * 没有可用 daemon 时任务留在 queued，等下一个 daemon 上线时补发。
     */
    submitTask({ url, filename = '', daemonId = '' }) {
        // 指定了 daemon 却不在线时直接报错，而不是排队等一个不确定会不会来的实例。
        if (daemonId && !this._findDaemon(daemonId)) {
            return { error: `daemon ${daemonId} 不在线` };
        }
        const now = Date.now();
        const id = crypto.randomUUID();
        this.sql.exec(
            `INSERT INTO tasks (id, url, filename, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
            id, url, filename, STATUS.QUEUED, now, now);

        const ws = daemonId ? this._findDaemon(daemonId) : this._pickDaemon();
        if (ws) {
            this._dispatch(ws, { id, url, filename });
        } else {
            console.log('当前没有 daemon 在线，任务排队', id);
        }
        return { task: this._task(id) };
    }

    /** listTasks 按创建时间倒序返回任务。 */
    listTasks({ limit = DEFAULT_LIMIT } = {}) {
        const rows = this.sql.exec(
            `SELECT * FROM tasks ORDER BY created_at DESC LIMIT ?`,
            Math.min(Math.max(Number(limit) || DEFAULT_LIMIT, 1), 200)).toArray();
        return { list: rows.map(_toTask), serverTime: Date.now() };
    }

    /**
     * cancelTask 取消任务：还没下发的直接置为 canceled，已下发的同时通知 daemon。
     * daemon 随后回报的失败结果不会覆盖 canceled 状态。
     */
    cancelTask(taskId) {
        const row = this._row(taskId);
        if (!row) {
            return { error: '任务不存在' };
        }
        if (!ACTIVE_STATUS.includes(row.status)) {
            return { error: '任务已结束，无需取消' };
        }
        this._notifyCancel(row);
        this.sql.exec(
            `UPDATE tasks SET status = ?, updated_at = ? WHERE id = ?`,
            STATUS.CANCELED, Date.now(), taskId);
        return { task: this._task(taskId) };
    }

    /**
     * deleteTask 删除任务记录。在途任务会先通知 daemon 取消。
     * 只删记录，桶里的文件不动——worker 没有对象存储的凭据，
     * 清理交给 R2 的生命周期规则或 daemon 侧。
     */
    deleteTask(taskId) {
        const row = this._row(taskId);
        if (!row) {
            return { error: '任务不存在' };
        }
        if (ACTIVE_STATUS.includes(row.status)) {
            this._notifyCancel(row);
        }
        this.sql.exec(`DELETE FROM tasks WHERE id = ?`, taskId);
        return { ok: true };
    }

    async webSocketMessage(ws, message) {
        // 契约规定所有消息都是 JSON 文本，二进制帧直接忽略。
        if (typeof message !== 'string') {
            console.warn('收到非文本消息，已忽略');
            return;
        }
        let envelope;
        try {
            envelope = JSON.parse(message);
        } catch (err) {
            console.warn('消息不是合法 JSON，已忽略:', err.message);
            return;
        }
        const meta = _getMeta(ws) ?? { daemonId: '', connectedAt: Date.now() };
        meta.lastSeen = Date.now();
        switch (envelope.type) {
            case 'hello':
                this._onHello(ws, meta, envelope.payload);
                break;
            case 'progress':
                this._onProgress(meta, envelope.payload);
                break;
            case 'result':
                this._onResult(meta, envelope.payload);
                break;
            default:
                console.warn('未知消息类型:', envelope.type);
        }
        _setMeta(ws, meta);
    }

    async webSocketClose(ws, code, reason, wasClean) {
        const meta = _getMeta(ws);
        console.log('daemon 断开', meta?.daemonId || '(未握手)', code, reason, wasClean);
        // 在途任务不动：daemon 侧任务不挂在连接上，重连后会补发进度与结果。
        // 走完关闭握手。1005/1006 是保留码，不能回传。
        _closeQuietly(ws, code >= 1000 && code < 5000 && code !== 1005 && code !== 1006 ? code : 1000, '');
    }

    async webSocketError(ws, error) {
        const meta = _getMeta(ws);
        console.error('daemon 连接异常', meta?.daemonId || '(未握手)', error);
        _closeQuietly(ws, 1011, '连接异常');
    }

    /** 处理 hello：记录身份、踢掉同名旧连接、回 welcome，并补发排队中的任务。 */
    _onHello(ws, meta, payload) {
        const hello = payload ?? {};
        meta.daemonId = hello.daemon_id || '';
        meta.version = hello.version || '';
        meta.maxConcurrency = hello.max_concurrency || 0;
        if (!meta.daemonId) {
            console.warn('hello 里没有 daemon_id，拒绝连接');
            _closeQuietly(ws, 1008, 'hello 缺少 daemon_id');
            return;
        }
        // daemon 断线重连时，旧连接的 close 可能还没到（或永远不会到），
        // 这里按 daemon_id 主动清理，避免在线列表里出现重复条目。
        for (const other of this.ctx.getWebSockets()) {
            if (other === ws) {
                continue;
            }
            if (_getMeta(other)?.daemonId === meta.daemonId) {
                console.log('踢掉同名 daemon 的旧连接', meta.daemonId);
                _closeQuietly(other, CLOSE_REPLACED, '同名 daemon 重新连接');
            }
        }
        console.log('daemon 上线', meta.daemonId, meta.version, meta.maxConcurrency);
        _send(ws, 'welcome', { server_time: Math.floor(Date.now() / 1000) });
        this._dispatchQueued(ws, meta.daemonId);
    }

    /** 进度上报：只更新未结束的任务，已取消的任务不会被拉回 running。 */
    _onProgress(meta, payload) {
        const p = payload ?? {};
        if (!p.task_id) {
            return;
        }
        this.sql.exec(
            `UPDATE tasks SET status = ?, stage = ?, transferred = ?, total = ?, daemon_id = ?, updated_at = ?
             WHERE id = ? AND status IN (?, ?, ?)`,
            STATUS.RUNNING, p.stage || '', p.transferred || 0, p.total || 0, meta.daemonId, Date.now(),
            p.task_id, STATUS.QUEUED, STATUS.DISPATCHED, STATUS.RUNNING);
    }

    /** 终态上报：成功则记下对象键与大小，失败则记错误原因。 */
    _onResult(meta, payload) {
        const p = payload ?? {};
        if (!p.task_id) {
            return;
        }
        const row = this._row(p.task_id);
        if (!row) {
            console.warn('收到未知任务的结果，已忽略', p.task_id);
            return;
        }
        const now = Date.now();
        // 用户已经取消的任务，daemon 回报的失败只补充错误信息，状态仍然是 canceled。
        if (row.status === STATUS.CANCELED && !p.ok) {
            this.sql.exec(
                `UPDATE tasks SET error = ?, elapsed_ms = ?, updated_at = ? WHERE id = ?`,
                p.error || '', p.elapsed_ms || 0, now, p.task_id);
            return;
        }
        const size = p.size || 0;
        this.sql.exec(
            `UPDATE tasks SET status = ?, stage = '', daemon_id = ?, download_url = ?, object_key = ?, size = ?,
                 content_type = ?, error = ?, elapsed_ms = ?, transferred = ?, total = ?, updated_at = ?
             WHERE id = ?`,
            p.ok ? STATUS.SUCCESS : STATUS.FAILED,
            meta.daemonId,
            p.url || '',
            p.key || '',
            size,
            p.content_type || '',
            p.error || '',
            p.elapsed_ms || 0,
            p.ok ? size : row.transferred,
            p.ok ? size : row.total,
            now,
            p.task_id);
        console.log('任务结束', p.task_id, p.ok ? 'ok' : `失败: ${p.error}`);
    }

    /** 把一个任务下发给指定连接，并把状态推进到 dispatched。 */
    _dispatch(ws, task) {
        const meta = _getMeta(ws);
        _send(ws, 'task', {
            task_id: task.id,
            url: task.url,
            filename: task.filename || undefined,
        });
        this.sql.exec(
            `UPDATE tasks SET status = ?, daemon_id = ?, updated_at = ? WHERE id = ?`,
            STATUS.DISPATCHED, meta?.daemonId || '', Date.now(), task.id);
        console.log('任务已下发', task.id, meta?.daemonId);
    }

    /** daemon 上线后补发排队中的任务。 */
    _dispatchQueued(ws, daemonId) {
        const rows = this.sql.exec(
            `SELECT id, url, filename FROM tasks WHERE status = ? ORDER BY created_at`,
            STATUS.QUEUED).toArray();
        if (!rows.length) {
            return;
        }
        console.log('补发排队任务', rows.length, '给', daemonId);
        for (const row of rows) {
            this._dispatch(ws, row);
        }
    }

    /** 给任务所属的 daemon 发 cancel；daemon 不在线时忽略（它重连后也不会再跑这个任务）。 */
    _notifyCancel(row) {
        if (!row.daemon_id) {
            return;
        }
        const ws = this._findDaemon(row.daemon_id);
        if (ws) {
            _send(ws, 'cancel', { task_id: row.id });
        }
    }

    /** 按 daemonId 找连接。 */
    _findDaemon(daemonId) {
        for (const ws of this.ctx.getWebSockets()) {
            if (_getMeta(ws)?.daemonId === daemonId) {
                return ws;
            }
        }
        return null;
    }

    /** 挑一个在途任务最少的 daemon，都没有则返回 null。 */
    _pickDaemon() {
        const load = this._daemonLoad();
        let best = null;
        let bestKey = null;
        for (const ws of this.ctx.getWebSockets()) {
            const meta = _getMeta(ws);
            if (!meta?.daemonId) {
                continue;
            }
            const key = [load.get(meta.daemonId) ?? 0, meta.daemonId];
            if (!bestKey || key[0] < bestKey[0] || (key[0] === bestKey[0] && key[1] < bestKey[1])) {
                best = ws;
                bestKey = key;
            }
        }
        return best;
    }

    /** 统计每个 daemon 身上未结束的任务数。 */
    _daemonLoad() {
        const rows = this.sql.exec(
            `SELECT daemon_id, COUNT(*) AS n FROM tasks WHERE status IN (?, ?, ?) GROUP BY daemon_id`,
            ...ACTIVE_STATUS).toArray();
        return new Map(rows.map(r => [r.daemon_id, r.n]));
    }

    _row(taskId) {
        if (!taskId) {
            return null;
        }
        const rows = this.sql.exec(`SELECT * FROM tasks WHERE id = ?`, taskId).toArray();
        return rows.length ? rows[0] : null;
    }

    _task(taskId) {
        const row = this._row(taskId);
        return row ? _toTask(row) : null;
    }
}

/** getHub 返回全局唯一的 DaemonHub 实例。 */
export function getHub(env) {
    return env.FILE_TUNNEL_DAEMON_HUB.get(env.FILE_TUNNEL_DAEMON_HUB.idFromName(HUB_NAME));
}

/** handleWs 把 daemon 的升级请求原样转交给 DaemonHub。 */
export function handleWs(req, env) {
    return getHub(env).fetch(req);
}

/** 数据库行转成前端用的任务对象。 */
function _toTask(row) {
    const filename = row.filename || _basename(row.object_key);
    return {
        id: row.id,
        url: row.url,
        filename,
        status: row.status,
        daemonId: row.daemon_id,
        stage: row.stage,
        transferred: row.transferred,
        total: row.total,
        size: row.size,
        contentType: row.content_type,
        error: row.error,
        elapsedMs: row.elapsed_ms,
        createdAt: row.created_at,
        updatedAt: row.updated_at,
        // 下载地址是 daemon 上传完成后拼好回报的，worker 只负责存和展示
        downloadUrl: row.download_url,
    };
}

function _basename(key) {
    if (!key) {
        return '';
    }
    const parts = key.split('/');
    return parts[parts.length - 1] || '';
}

/** 按 protocol.Envelope 的形状发一条消息。 */
function _send(ws, type, payload) {
    const envelope = { type };
    if (payload !== undefined) {
        envelope.payload = payload;
    }
    try {
        ws.send(JSON.stringify(envelope));
    } catch (err) {
        console.error('下发消息失败', type, err);
    }
}

function _getMeta(ws) {
    try {
        return ws.deserializeAttachment();
    } catch {
        return null;
    }
}

function _setMeta(ws, meta) {
    ws.serializeAttachment(meta);
}

/** 关闭连接，忽略「已经关了」之类的报错。 */
function _closeQuietly(ws, code, reason) {
    try {
        ws.close(code, reason);
    } catch (err) {
        console.warn('关闭连接失败:', err.message);
    }
}
