// Load test for the ingest path: many launch monitors at once, each
// opening a session, sending its shots and closing it.
//
//   make load                  # needs run-api + run-processor
//   make load K6_ARGS="--vus 100 --duration 2m"
//
// Every shot is a real write: a shot row and an outbox row in one
// transaction, then the relay, Pub/Sub and the processor behind it.
import http from 'k6/http';
import { check, sleep } from 'k6';

const API = __ENV.API || 'http://localhost:8080';
const KEY = __ENV.SHOTLINE_API_KEY;
const SHOTS = Number(__ENV.SHOTS || 12);

export const options = {
  scenarios: {
    bays: {
      executor: 'ramping-vus',
      stages: [
        { duration: '15s', target: 50 }, // a range filling up
        { duration: '30s', target: 50 },
        { duration: '10s', target: 0 },
      ],
    },
  },
  thresholds: {
    // A shot must show up on the bay's screen at once; the write path is
    // the part we own, so it gets the tight budget.
    'http_req_duration{name:shot}': ['p(95)<150', 'p(99)<400'],
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
  },
};

export function setup() {
  if (!KEY) throw new Error('set SHOTLINE_API_KEY (make load does it for you)');
}

const headers = (idem) => ({
  Authorization: `Bearer ${KEY}`,
  'Content-Type': 'application/json',
  ...(idem ? { 'Idempotency-Key': idem } : {}),
});

const clubs = ['pw', '7i', 'dr'];

export default function () {
  const start = http.post(`${API}/v1/sessions`, null, { headers: headers(), tags: { name: 'start' } });
  if (!check(start, { 'session started': (r) => r.status === 201 })) return;
  const id = start.json('id');

  for (let seq = 1; seq <= SHOTS; seq++) {
    const shot = {
      seq,
      club: clubs[Math.floor((seq - 1) / 4) % clubs.length],
      ball_speed_mph: 95 + Math.random() * 60,
      launch_angle_deg: 10 + Math.random() * 15,
      launch_direction_deg: Math.random() * 6 - 3,
      spin_rpm: 2500 + Math.random() * 6000,
      spin_axis_deg: Math.random() * 10 - 5,
      captured_at: new Date().toISOString(),
    };
    const r = http.post(`${API}/v1/sessions/${id}/shots`, JSON.stringify(shot), {
      headers: headers(`${id}-${seq}`),
      tags: { name: 'shot' },
    });
    check(r, { 'shot recorded': (r) => r.status === 201 });
    sleep(0.2 + Math.random() * 0.3); // a golfer is not a for-loop
  }

  const close = http.post(`${API}/v1/sessions/${id}/close`, null, {
    headers: headers(`close-${id}`),
    tags: { name: 'close' },
  });
  check(close, { 'session closed': (r) => r.status === 200 || r.status === 202 });
}
