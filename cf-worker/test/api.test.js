import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createTestHarness } from 'wrangler';

// 用构建后的 Worker 测试鉴权，KV 和 Durable Object 都只在本地运行。
const server = createTestHarness({
    workers: [{ configPath: './dist/cf_worker_file_tunnel/wrangler.json' }],
});

before(async () => {
    await server.listen();
    const { authdata } = await server.getWorker().getEnv();
    await authdata.put('api-token', 'daemon-token, api-token-for-test');
    await authdata.put('login-user-test', JSON.stringify({ name: 'test' }));
});
after(() => server.close());

async function post(method, body = {}, headers = { Authorization: 'Bearer api-token-for-test' }) {
    const response = await server.getWorker().fetch('/api/' + method, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...headers },
        body: JSON.stringify(body),
    });
    assert.equal(response.status, 200);
    return response.json();
}

test('Bearer 和查询参数共用 token，保留 Cookie 登录', async () => {
    assert.equal((await post('user')).name, 'api');
    assert.equal((await post('user?token=api-token-for-test', {}, {})).name, 'api');
    assert.equal((await post('user', {}, { Authorization: 'bearer daemon-token' })).name, 'api');
    assert.equal((await post('user', {}, { Cookie: 'uid=test' })).name, 'test');
    assert.equal((await post('taskGet', {}, {})).error, 302);
    for (const Authorization of ['Bearer wrong', 'Bearer']) {
        assert.equal((await post('taskGet?token=daemon-token', {}, { Authorization })).error, 302);
    }
});

test('taskGet 拒绝无效 ID，区分不存在的任务', async () => {
    for (const taskId of [undefined, '  ', 123]) {
        assert.equal((await post('taskGet', { taskId })).error, '请提供有效的任务 ID');
    }
    assert.equal((await post('taskGet', { taskId: 'unknown' })).error, '任务不存在');
});

test('taskList 可跨过 200 条限制，同一毫秒的任务和翻页时的增删不影响定位', async t => {
    const empty = await post('taskList');
    assert.deepEqual(empty.list, []);
    assert.equal(empty.nextCursor, '');
    const sql = await server.getWorker().getDurableObjectStorage('DaemonHub', { name: 'hub' });
    t.after(() => sql.exec("DELETE FROM tasks WHERE id LIKE 'page-%'"));
    await sql.exec(`WITH RECURSIVE seq(n) AS (
        SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 201
    ) INSERT INTO tasks (id, status, created_at, updated_at)
        SELECT printf('page-%03d', n), 'success', 1000, 1000 FROM seq`);
    assert.equal((await post('taskList')).list.length, 50);
    const first = await post('taskList', { limit: 300 });
    assert.deepEqual(first.list.map(task => task.id),
        Array.from({ length: 200 }, (_, i) => 'page-' + String(201 - i).padStart(3, '0')));
    assert.ok(first.nextCursor);
    assert.equal((await post('taskDelete', { taskId: first.list.at(-1).id })).ok, true);
    await sql.exec(`INSERT INTO tasks (id, status, created_at, updated_at)
        VALUES ('page-new', 'queued', 1001, 1001), ('page-old', 'failed', 999, 999)`);
    const last = await post('taskList', { limit: 2, cursor: first.nextCursor });
    assert.deepEqual(last.list.map(task => task.id), ['page-001', 'page-old']);
    assert.equal(last.nextCursor, '');
    for (const cursor of ['invalid', 123, '9999999999999999999:id']) {
        assert.equal((await post('taskList', { cursor })).error, '任务列表游标无效');
    }
});

test('按 ID 查询任务进度，成功后返回 daemon 上报的下载地址', async t => {
    const { task } = await post('taskSubmit', { url: 'https://source.example/file.zip' });
    const taskId = task.id;
    const getTask = async () => (await post('taskGet', { taskId })).task;
    assert.equal(task.status, 'queued');
    assert.equal(task.downloadUrl, '');
    assert.deepEqual(await getTask(), task);

    const { webSocket } = await server.getWorker().fetch('/api/daemon/ws?token=daemon-token', {
        headers: { Upgrade: 'websocket' },
    });
    webSocket.accept();
    t.after(() => webSocket.close());
    const send = (type, payload) => webSocket.send(JSON.stringify({ type, payload }));
    send('hello', { daemon_id: 'test' });
    await t.waitFor(async () => assert.equal((await getTask()).status, 'dispatched'));
    send('progress', { task_id: taskId, stage: 'upload', transferred: 10, total: 20 });
    await t.waitFor(async () => assert.equal((await getTask()).status, 'running'));
    const running = await getTask();
    assert.equal(running.transferred, 10);
    assert.equal(running.downloadUrl, '');

    const url = 'https://download.example/file.zip';
    send('result', { task_id: taskId, ok: true, size: 20, url });
    await t.waitFor(async () => assert.equal((await getTask()).status, 'success'));
    const completed = (await post('taskGet', { id: taskId })).task;
    assert.equal(completed.downloadUrl, url);
    assert.deepEqual(completed, (await post('taskList')).list.find(item => item.id === taskId));
});
