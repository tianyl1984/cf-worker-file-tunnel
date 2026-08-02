import { DurableObject } from 'cloudflare:workers';

/**
 * DaemonHub 持有所有 daemon 的 WebSocket 长连接。
 *
 * 全局只有一个实例（idFromName(HUB_NAME)），所以「当前在线的 daemon」就等于
 * 这个实例上还活着的连接集合，不需要额外的心跳表或 KV 记录。
 *
 * 用的是 hibernation API（ctx.acceptWebSocket）：连接空闲时 DO 可以从内存换出，
 * 不产生计费时长；协议层的 ping/pong 由 runtime 自动处理，不会把 DO 唤醒。
 * 每条连接的 daemon 信息挂在 attachment 上，换出再换入后仍然读得到。
 */

/** 全局唯一 hub 实例的名字。 */
const HUB_NAME = 'hub';

/** 同名 daemon 重连时踢掉旧连接用的 close code（4000+ 是应用自定义区间）。 */
const CLOSE_REPLACED = 4000;

export class DaemonHub extends DurableObject {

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
            });
        }
        list.sort((a, b) => a.daemonId.localeCompare(b.daemonId));
        return { list, serverTime: now };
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
            case 'result':
                // TODO 任务编排接入后在这里更新任务状态
                console.log(`收到 ${envelope.type}`, meta.daemonId, JSON.stringify(envelope.payload));
                break;
            default:
                console.warn('未知消息类型:', envelope.type);
        }
        _setMeta(ws, meta);
    }

    async webSocketClose(ws, code, reason, wasClean) {
        const meta = _getMeta(ws);
        console.log('daemon 断开', meta?.daemonId || '(未握手)', code, reason, wasClean);
        // 走完关闭握手。1005/1006 是保留码，不能回传。
        _closeQuietly(ws, code >= 1000 && code < 5000 && code !== 1005 && code !== 1006 ? code : 1000, '');
    }

    async webSocketError(ws, error) {
        const meta = _getMeta(ws);
        console.error('daemon 连接异常', meta?.daemonId || '(未握手)', error);
        _closeQuietly(ws, 1011, '连接异常');
    }

    /** 处理 hello：记录身份、踢掉同名旧连接、回 welcome。 */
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
