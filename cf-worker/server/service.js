import util from './util.js';
import dataUtil from './dataUtil.js';
import { getHub } from './daemonHub.js';

export default {

    // 当前在线的 daemon 列表
    async daemonList(body, env, ctx) {
        return await getHub(env).listDaemons();
    },

}
