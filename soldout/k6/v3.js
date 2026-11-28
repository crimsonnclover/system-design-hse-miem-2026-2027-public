// V3: атомарная группа → заказ → оплата → билеты либо освобождение всех hold.
// Свежие данные обязательны для сравнения uniform/hot и до/после.
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';
import { Counter, Rate, Trend } from 'k6/metrics';
import { BASE_URL, EVENT_ID, SECTORS_PER_EVENT, sectorID, uuid } from './lib.js';

const rate = Number(__ENV.V3_RATE || 20);
const duration = __ENV.V3_DURATION || '60s';
const mode = __ENV.V3_MODE || 'uniform';
const seed = Number(__ENV.V3_SEED || 101);
const groupOK = new Trend('v3_group_ms', true);
const groupConflict = new Trend('v3_group_conflict_ms', true);
const orderTime = new Trend('v3_order_ms', true);
const payTime = new Trend('v3_pay_ms', true);
const ticketsTime = new Trend('v3_tickets_ms', true);
const releaseTime = new Trend('v3_release_ms', true);
const replayTime = new Trend('v3_replay_ms', true);
const serverErrors = new Rate('v3_5xx');
const technicalErrors = new Rate('v3_technical_errors');
const unexpected4xx = new Rate('v3_unexpected_4xx');
const groupSuccess = new Rate('v3_group_success');
const groups = new Counter('v3_groups');
const seats = new Counter('v3_seats');
const paid = new Counter('v3_paid_orders');
const conflicts = new Counter('v3_conflicts');
const integrity = new Rate('v3_integrity');

export const options = {
  scenarios: {
    warmup: { executor: 'constant-arrival-rate', rate, timeUnit: '1s', duration: '10s', preAllocatedVUs: 50, maxVUs: 200, gracefulStop: '3s' },
    measure: { executor: 'constant-arrival-rate', rate, timeUnit: '1s', startTime: '13s', duration, preAllocatedVUs: 50, maxVUs: 200, gracefulStop: '3s' },
  },
  thresholds: {
    v3_group_ms: ['p(99)<=300'],
    v3_order_ms: ['p(99)<=300'],
    v3_pay_ms: ['p(99)<=1500'],
    v3_tickets_ms: ['p(99)<=200'],
    v3_release_ms: ['p(99)<=200'],
    v3_group_success: ['rate>=0.95'],
    v3_5xx: ['rate<0.001'],
    v3_technical_errors: ['rate<0.001'],
    v3_unexpected_4xx: ['rate==0'],
    v3_integrity: ['rate==1'],
    'dropped_iterations{scenario:measure}': ['count==0'],
  },
  summaryTrendStats: ['avg', 'p(50)', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  if (!['uniform', 'hot'].includes(mode)) throw new Error('V3_MODE: uniform или hot');
  if (SECTORS_PER_EVENT - 2 < 2) throw new Error('Нужен seed минимум 4000 мест, включая два seated-сектора');
  console.log(JSON.stringify({ event: EVENT_ID, mode, rate, duration, seed, warmup: '10s', measureStart: '13s' }));
}

function measured() { return exec.scenario.name === 'measure'; }
function verify(ok, label) {
  check(ok, { [label]: (v) => v });
  if (measured()) integrity.add(ok);
  return ok;
}
function json(res) { try { return res.json(); } catch (_) { return {}; } }
function request(method, path, body, headers, name, expected, trend) {
  const res = http.request(method, `${BASE_URL}${path}`, body === null ? null : JSON.stringify(body), {
    headers: Object.assign({ 'Content-Type': 'application/json' }, headers),
    tags: { name, phase: exec.scenario.name }, timeout: '5s',
  });
  if (measured()) {
    serverErrors.add(res.status >= 500);
    technicalErrors.add(res.status === 0 || res.status >= 500);
    unexpected4xx.add(res.status >= 400 && res.status < 500 && !expected.includes(res.status));
    if (trend && expected.includes(res.status)) trend.add(res.timings.duration);
  }
  return res;
}

export default function () {
  // Смесь зависит от номера итерации, а не планирования VU или случайных UUID.
  let state = (seed + exec.scenario.iterationInTest + (measured() ? 1000000 : 0)) >>> 0;
  function random() { state = (Math.imul(state, 1664525) + 1013904223) >>> 0; return state / 4294967296; }
  // Первые коррелированные значения LCG пропускаются перед выбором распределения.
  for (let i = 0; i < 8; i++) random();
  const nRoll = random();
  const n = nRoll < 0.1 ? 1 : nRoll < 0.6 ? 2 : nRoll < 0.8 ? 3 : 4;
  const sector = sectorID(random() < (mode === 'hot' ? 0.8 : 0.5) ? 1 : 2);
  const buy = random() < 0.3;
  const repeat = random() < 0.1;
  const user = uuid();
  const joined = request('POST', `/v1/events/${EVENT_ID}/queue/join`, { user_id: user }, {}, 'queue_join', [200]);
  if (!verify(joined.status === 200, 'queue 200')) return;
  const body = { event_id: EVENT_ID, sector_id: sector, user_id: user, count: n };
  const headers = { 'X-Admission-Token': json(joined).token, 'Idempotency-Key': uuid() };
  const res = request('POST', '/v1/holds/group', body, headers, 'group', [201, 409]);
  if (measured()) {
    groupSuccess.add(res.status === 201);
    if (res.status === 201) groupOK.add(res.timings.duration);
    if (res.status === 409) { groupConflict.add(res.timings.duration); conflicts.add(1, { reason: (json(res).error || {}).code || 'unknown' }); }
  }
  if (res.status === 409) {
    verify(['group_unavailable', 'group_contention'].includes((json(res).error || {}).code), 'ожидаемый конфликт группы');
    return;
  }
  if (!verify(res.status === 201, 'group 201')) return;
  const g = json(res);
  if (!verify(g.holds && g.holds.length === n && new Set(g.holds.map(h => h.seat_id)).size === n, 'полная группа')) return;
  if (measured()) { groups.add(1); seats.add(n); }
  if (repeat) {
    const again = request('POST', '/v1/holds/group', body, headers, 'group_replay', [200], replayTime);
    const copy = json(again);
    verify(again.status === 200 && copy.group_id === g.group_id && copy.expires_at === g.expires_at && JSON.stringify((copy.holds || []).map(h => h.id)) === JSON.stringify(g.holds.map(h => h.id)), 'повтор без новых мест');
  }
  if (!buy) {
    for (const h of g.holds) {
      const released = request('DELETE', `/v1/holds/${h.id}`, null, {}, 'release', [204], releaseTime);
      verify(released.status === 204, 'release 204');
    }
    return;
  }
  const order = request('POST', '/v1/orders', { user_id: user, hold_ids: g.holds.map(h => h.id) }, { 'Idempotency-Key': uuid() }, 'order', [201], orderTime);
  if (!verify(order.status === 201, 'order 201')) return;
  const payment = request('POST', `/v1/orders/${json(order).id}/pay`, null, {}, 'pay', [200], payTime);
  if (!verify(payment.status === 200 && json(payment).status === 'paid', 'pay paid')) return;
  if (measured()) paid.add(1);
  const response = request('GET', `/v1/users/${user}/tickets`, null, {}, 'tickets', [200], ticketsTime);
  const actual = (json(response).tickets || []).map(t => t.seat_id).sort((a,b) => a-b);
  const wanted = g.holds.map(h => h.seat_id).sort((a,b) => a-b);
  verify(response.status === 200 && JSON.stringify(actual) === JSON.stringify(wanted), 'ровно N билетов на выбранные места');
}
