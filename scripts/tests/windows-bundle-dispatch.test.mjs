import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { collectBuild, dispatchBackup } from '../windows-bundle-dispatch.mjs';

const now = Date.parse('2026-12-05T10:10:00Z');
const hosted = {
  id: 20,
  display_title: 'Windows Bundle 12.3 hosted',
  status: 'queued',
};
const backup = {
  id: 21,
  display_title: 'Windows Bundle 12.3 self-hosted',
  status: 'in_progress',
};
const job = {
  status: 'queued',
  created_at: '2026-12-05T10:06:59Z',
  labels: ['windows-latest'],
  runner_name: '',
};
const parent = {
  path: '.github/workflows/release.yml',
  head_repository: { full_name: 'songloft-org/songloft' },
  head_branch: 'main',
  event: 'push',
  run_attempt: 3,
  status: 'in_progress',
};
const runner = {
  status: 'online',
  busy: false,
  labels: [{ name: 'songloft-release-win-x64' }],
};
const runnerGroup = {
  id: 5,
  name: 'songloft-release',
  visibility: 'selected',
  restricted_to_workflows: true,
  selected_workflows: ['songloft-org/songloft/.github/workflows/windows-bundle.yml@refs/heads/main'],
};

function fixtures({ jobs = [job], runners = [runner], release = parent, builds = [[hosted]], groups = [runnerGroup] } = {}) {
  const dispatches = [];
  let jobReads = 0;
  let listReads = 0;
  const api = async (path, body) => {
    if (path.endsWith('/actions/runs/12')) return release;
    if (path.endsWith('/actions/runs/20/jobs')) {
      return { jobs: [jobs[Math.min(jobReads++, jobs.length - 1)]] };
    }
    if (path.includes('/actions/workflows/windows-bundle.yml/runs?')) {
      return { workflow_runs: builds[Math.min(listReads++, builds.length - 1)] };
    }
    if (path === 'orgs/songloft-org/actions/runner-groups?per_page=100') return { runner_groups: groups };
    if (path === 'orgs/songloft-org/actions/runner-groups/5/runners?per_page=100&page=1') return { runners };
    if (path.endsWith('/actions/workflows/windows-bundle.yml/dispatches')) {
      dispatches.push(body);
      return { workflow_run_id: backup.id };
    }
    assert.fail(`Unexpected GitHub API call: ${path}`);
  };
  return { api, dispatches };
}

const options = { now, log: () => {} };

test('dispatches a matching idle runner for an official job queued over three minutes', async () => {
  const { api, dispatches } = fixtures();
  assert.equal(await dispatchBackup(api, options), true);
  assert.deepEqual(dispatches, [
    { ref: 'main', inputs: { release_run_id: '12', release_attempt: '3', execution: 'self-hosted' } },
  ]);
});

for (const [name, configuration] of [
  ['the official job has queued for less than three minutes', {
    jobs: [{ ...job, created_at: '2026-12-05T10:08:00Z' }],
  }],
  ['GitHub has assigned a runner while the standby check was in progress', {
    jobs: [job, { ...job, runner_name: 'GitHub Actions 11' }],
  }],
  ['GitHub has started the official build', { jobs: [{ ...job, status: 'in_progress' }] }],
  ['the standby runner is offline', { runners: [{ ...runner, status: 'offline' }] }],
  ['the standby runner is busy', { runners: [{ ...runner, busy: true }] }],
  ['no standby runner matches the build label', { runners: [{ ...runner, labels: [{ name: 'macOS' }] }] }],
  ['the runner group allows unrestricted workflows', { groups: [{ ...runnerGroup, restricted_to_workflows: false }] }],
  ['a standby run already exists', { builds: [[hosted, backup]] }],
  ['a standby run appears during the runner check', { builds: [[hosted], [hosted, backup]] }],
  ['the parent Release was canceled or superseded', { release: { ...parent, status: 'completed' } }],
  ['the parent Release is for a different attempt', { release: { ...parent, run_attempt: 4 } }],
  ['the request refers to a run on a PR branch', { release: { ...parent, head_branch: 'test', event: 'pull_request' } }],
]) {
  test(`leaves the official build running when ${name}`, async () => {
    const { api, dispatches } = fixtures(configuration);
    assert.equal(await dispatchBackup(api, options), false);
    assert.deepEqual(dispatches, []);
  });
}

async function collector(t, { officialRuns, standbyRuns, corrupt = [] }) {
  const directory = await mkdtemp(join(tmpdir(), 'windows-bundle-'));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const downloads = [];
  const cancellations = [];
  let reads = 0;
  const api = async (path) => {
    if (path.endsWith('/dispatches')) return { workflow_run_id: hosted.id };
    if (path.endsWith('/actions/runs/20')) return officialRuns[Math.min(reads++, officialRuns.length - 1)];
    if (path.includes('/windows-bundle.yml/runs?')) {
      return { workflow_runs: standbyRuns[Math.min(reads - 1, standbyRuns.length - 1)] };
    }
    const match = /\/runs\/(\d+)\/cancel$/.exec(path);
    if (match) return cancellations.push(Number(match[1]));
    assert.fail(`Unexpected GitHub API call: ${path}`);
  };
  await collectBuild(api, '12', '3', directory, '42', {
    download: async (id) => {
      downloads.push(id);
      if (corrupt.includes(id)) throw new Error('Incorrect digest');
    },
    pause: async () => {},
    log: { log: () => {}, error: () => {}, warn: () => {} },
  });
  return { downloads, cancellations };
}

const hostedSuccess = { ...hosted, status: 'completed', conclusion: 'success', updated_at: '2026-12-05T10:09:06Z' };
const backupSuccess = { ...backup, status: 'completed', conclusion: 'success', updated_at: '2026-12-05T10:09:05Z', actor: { id: 42 } };

test('takes one verified standby package and cancels the still queued hosted run', async (t) => {
  const result = await collector(t, { officialRuns: [hosted], standbyRuns: [[backupSuccess]] });
  assert.deepEqual(result, { downloads: [backup.id], cancellations: [hosted.id] });
});

test('uses the official package if the standby package fails verification', async (t) => {
  const result = await collector(t, {
    officialRuns: [hosted, hostedSuccess],
    standbyRuns: [[backupSuccess]],
    corrupt: [backup.id],
  });
  assert.deepEqual(result, { downloads: [backup.id, hosted.id], cancellations: [] });
});

test('ignores a matching standby run triggered by another account', async (t) => {
  const result = await collector(t, {
    officialRuns: [hostedSuccess],
    standbyRuns: [[{ ...backupSuccess, actor: { id: 13 } }]],
  });
  assert.deepEqual(result, { downloads: [hosted.id], cancellations: [] });
});
