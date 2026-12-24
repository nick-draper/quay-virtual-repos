// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

// k6 load test for quay-virtual-repos. Pinned tool version: k6 v2.4.0.
//
// Simulates what CRI-O does on an image pull: HEAD/GET the manifest, then GET
// each layer (which the proxy answers with a 307 to object storage).
//
// Two targets, so you can measure the proxy's own overhead:
//   TARGET=proxy  (default) Basic auth to the proxy, virtual repo path
//   TARGET=direct           Bearer token straight to Quay, real org path
//
// Environment:
//   BASE      https://registry.apps.example.com  (or https://quay.example.com for direct)
//   CREDS     user:password
//   REPO      proxy: redhat-operators/openshift-pipelines/<repo>
//             direct: pipelines-1-19/openshift-pipelines/<repo>
//   DIGESTS   comma-separated manifest digests to pull (mix of old and new orgs)
//   BLOBS     comma-separated layer digests (optional)
//   RATE      peak requests per second (default 200)
//   DURATION  time at peak (default 5m)
//   FOLLOW    "true" to follow storage redirects and download layer bytes
import http from 'k6/http';
import encoding from 'k6/encoding';
import { check } from 'k6';
import { Trend, Rate } from 'k6/metrics';

const BASE = __ENV.BASE;
const TARGET = __ENV.TARGET || 'proxy';
const REPO = __ENV.REPO;
const DIGESTS = (__ENV.DIGESTS || '').split(',').filter(Boolean);
const BLOBS = (__ENV.BLOBS || '').split(',').filter(Boolean);
const RATE = parseInt(__ENV.RATE || '200', 10);
const DURATION = __ENV.DURATION || '5m';
const FOLLOW = __ENV.FOLLOW === 'true';

const ACCEPT = [
  'application/vnd.oci.image.index.v1+json',
  'application/vnd.oci.image.manifest.v1+json',
  'application/vnd.docker.distribution.manifest.list.v2+json',
  'application/vnd.docker.distribution.manifest.v2+json',
].join(',');

const manifestLatency = new Trend('manifest_latency', true);
const blobLatency = new Trend('blob_latency', true);
const unexpected = new Rate('unexpected_status');

export const options = {
  insecureSkipTLSVerify: false,
  scenarios: {
    pulls: {
      executor: 'ramping-arrival-rate',
      startRate: 10,
      timeUnit: '1s',
      preAllocatedVUs: 50,
      maxVUs: 500,
      stages: [
        { target: RATE, duration: '1m' },   // ramp up
        { target: RATE, duration: DURATION }, // hold at peak
        { target: 0, duration: '30s' },     // ramp down
      ],
    },
  },
  thresholds: {
    unexpected_status: ['rate<0.01'],
    manifest_latency: ['p(95)<250', 'p(99)<500'],
    blob_latency: ['p(95)<250'],
  },
};

export function setup() {
  if (!BASE || !REPO || DIGESTS.length === 0) {
    throw new Error('Set BASE, REPO and DIGESTS');
  }
  if (TARGET === 'proxy') {
    return { auth: 'Basic ' + encoding.b64encode(__ENV.CREDS) };
  }
  // Direct to Quay: get one pull token, the same way a client would.
  const host = BASE.replace(/^https?:\/\//, '');
  const res = http.get(
    `${BASE}/v2/auth?service=${host}&scope=repository:${REPO}:pull`,
    { headers: { Authorization: 'Basic ' + encoding.b64encode(__ENV.CREDS) } },
  );
  if (res.status !== 200) throw new Error(`token request failed: ${res.status}`);
  return { auth: 'Bearer ' + res.json('token') };
}

export default function (data) {
  const headers = { Authorization: data.auth, Accept: ACCEPT };
  const digest = DIGESTS[Math.floor(Math.random() * DIGESTS.length)];

  // CRI-O usually HEADs the manifest, then GETs it.
  const head = http.head(`${BASE}/v2/${REPO}/manifests/${digest}`, {
    headers, tags: { op: 'manifest_head' },
  });
  const get = http.get(`${BASE}/v2/${REPO}/manifests/${digest}`, {
    headers, tags: { op: 'manifest_get' },
  });
  manifestLatency.add(get.timings.duration);
  const manifestOK = check(get, { 'manifest 200': (r) => r.status === 200 }) && head.status === 200;
  unexpected.add(!manifestOK);

  if (BLOBS.length > 0) {
    const blob = BLOBS[Math.floor(Math.random() * BLOBS.length)];
    const res = http.get(`${BASE}/v2/${REPO}/blobs/${blob}`, {
      headers: { Authorization: data.auth },
      redirects: FOLLOW ? 5 : 0,
      tags: { op: 'blob' },
      responseType: FOLLOW ? 'none' : 'text',
    });
    blobLatency.add(res.timings.duration);
    const blobOK = FOLLOW
      ? res.status === 200
      : res.status === 307 || res.status === 302 || res.status === 200;
    unexpected.add(!check(res, { 'blob ok': () => blobOK }));
  }
}
