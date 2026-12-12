import http from 'k6/http';
import { check } from 'k6';     // check 用来检查响应
import exec from 'k6/execution';    // 用来获取当前迭代编号
import { Counter } from 'k6/metrics';   // 自定义计数器

const BASE_URL =
    __ENV.BASE_URL || 'http://127.0.0.1:8080';

const MODE = __ENV.MODE || 'warm';
const ID = __ENV.ID;    // 默认反复访问同一个ID
// VUS(Virtual Users)虚拟用户数 Number的作用将文本转成数字
const VUS = Number(__ENV.VUS || 50);    
const RATE = Number(__ENV.RATE || 50);
const START_ID = Number(__ENV.START_ID || 1000000000);

const status200 = new Counter('status_200');
const status404 = new Counter('status_404');
const status429 = new Counter('status_429');
const statusOther = new Counter('status_other');

let scenario;

switch (MODE) {
    case 'warm':    // 同一个存在的ID，测试热点任务读取  A
    case 'negative':        // 同一个不存在的ID   B
        scenario = {
            executor: 'constant-vus',   // 固定用户数，保持VUS个并发用户，在5s内持续循环发送请求(不限总次数)
            vus: VUS,
            duration: '5s',
        };
        break;
    
    // 同一个存在的ID 跳过预热，每个用户只读一次，最多等待15s。
    // 用来制造“一瞬间 VUS 个并发请求同时落到同一个冷 Key 上”的效果（测试缓存击穿 / singleflight）。
    case 'cold':    // C
        scenario = {
            // 这个执行器会在一瞬间一次性把VUS个虚拟用户全部拉起来
            executor: 'per-vu-iterations',
            vus: VUS,
            iterations: 1,
            maxDuration: '15s',
        };
        break;
    
    // 每轮使用不同的ID，按指定速率启动求情迭代。
    // 当大量“缓存未命中、且无法被 singleflight 合并”的随机冷 Key 请求涌入时，
    // 服务端的回源限流器能否把多余流量拦截成 429，从而保护后端数据库不被打垮（常见于恶意刷不存在的随机 ID / 缓存穿透场景）
    case 'limit':   //  D
        scenario = {
            executor: 'constant-arrival-rate',
            rate: RATE,
            timeUnit: '1s',
            duration: '10s',
            preAllocatedVUs: 50,
            maxVUs: 100,
        };
        break;

    default:
        throw new Error(`Unknown MODE: ${MODE}`);
}

export const options = {
    scenarios: {
        task_read: scenario,
    },
    summaryTrendStats: [
        'avg',
        'med',
        'p(95)',
        'p(99)',
        'max',
    ],
    thresholds: {
        checks: ['rate==1'],
        http_req_failed: ['rate==0'],
    },
};

if (MODE === 'limit') {
    http.setResponseCallback(
        http.expectedStatuses(404, 429)
    );
} else if (MODE === 'negative') {
    http.setResponseCallback(
        http.expectedStatuses(404)
    );
} else {
    http.setResponseCallback(
        http.expectedStatuses(200)
    );
}

// 热点和空值缓存实验：先执行一次请求完成预热。
// 冷 Key 和限流实验：不能提前查询目标 ID。
export function setup() {
    if (MODE === 'warm' || MODE === 'negative') {
        const expected = MODE === 'warm' ? 200 : 404;
        const res = http.get(`${BASE_URL}/tasks/${ID}`);    // 预热一次

        if (res.status !== expected) {
            throw new Error(`Warmup failed: ${res.status}`);
        }
    }
    // cold和limit跳过预热
}

// 每个虚拟用户每轮实际做什么
export default function () {
    // limit 条件下每次要请求不同的id
    const taskID = MODE === 'limit'
        ? START_ID + exec.scenario.iterationInTest
        : ID;

    const res = http.get(
        `${BASE_URL}/tasks/${taskID}`,
        {
            tags: { name: 'GET /tasks/:id' },
        }
    );

    status200.add(res.status === 200 ? 1 : 0);
    status404.add(res.status === 404 ? 1 : 0);
    status429.add(res.status === 429 ? 1 : 0);

    statusOther.add(
        [200, 404, 429].includes(res.status) ? 0 : 1
    );
    // 每次迭代在请求完成后，都会走这里，用来断言这一次迭代的状态码和返回体
    check(res, {
        'expected response': (r) => {
            try {
                if (MODE === 'limit') {
                    return (
                        (r.status === 404 &&
                            r.json('error.code') === 'TASK_NOT_FOUND') ||
                        (r.status === 429 &&
                            r.json('error.code') === 'RATE_LIMITED')
                    );
                }

                if (MODE === 'negative') {
                    return r.status === 404 &&
                        r.json('error.code') === 'TASK_NOT_FOUND';
                }

                return r.status === 200 &&
                    String(r.json('id')) === String(taskID);
            } catch (_) {
                return false;
            }
        },
    });
}
