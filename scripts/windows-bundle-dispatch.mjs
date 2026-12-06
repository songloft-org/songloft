import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { createReadStream, createWriteStream } from 'node:fs';
import { appendFile, mkdir, open, readFile, rename, rm, writeFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import { pipeline } from 'node:stream/promises';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

const repository = 'songloft-org/songloft';
const workflow = 'windows-bundle.yml';
const runnerGroup = 'songloft-release';
const runnerLabel = 'songloft-release-win-x64';
const packageName = 'songloft-bundled-windows-x64.zip';
const pollInterval = 15_000;
const queueThreshold = 180_000;
const dispatcherJobName = 'Dispatch Flutter Windows Bundle';
const runPattern = /^Windows Bundle (\d+)\.(\d+) (hosted|self-hosted)$/;
const runTitle = (id, attempt, execution) => `Windows Bundle ${id}.${attempt} ${execution}`;

function makeApi(token) {
  return async (path, body) => {
    const options = {
      method: body === undefined ? 'GET' : 'POST',
      headers: {
        Accept: 'application/vnd.github+json',
        Authorization: `Bearer ${token}`,
        'X-GitHub-Api-Version': '2026-03-10',
      },
      body: body === undefined ? undefined : JSON.stringify(body),
    };
    const url = `https://api.github.com/${path}`;
    const fetchApi = () => fetch(url, { ...options, signal: AbortSignal.timeout(15_000) });
    let response = await fetchApi().catch((error) => {
      if (body !== undefined) throw error;
      return null;
    });
    if (body === undefined && (!response || response.status >= 500 || response.status === 429)) {
      await sleep(2_000);
      response = await fetchApi();
    }
    if (!response.ok) {
      throw new Error(`GitHub API ${response.status} for ${path}`);
    }
    return response.status === 204 || response.status === 202 ? undefined : response.json();
  };
}

const repoApi = (api, path, body) => api(`repos/${repository}/${path}`, body);
const getRun = (api, id) => repoApi(api, `actions/runs/${id}`);
const listBuilds = async (api) => {
  const result = await repoApi(api, `actions/workflows/${workflow}/runs?event=workflow_dispatch&branch=main&per_page=100`);
  return result.workflow_runs;
};
const launch = (api, id, attempt, execution) => repoApi(api, `actions/workflows/${workflow}/dispatches`, {
  ref: 'main',
  inputs: { release_run_id: String(id), release_attempt: String(attempt), execution },
});

async function parentReleaseProblem(api, run, id, attempt) {
  if (run.path !== '.github/workflows/release.yml') return `parent workflow path is ${run.path}`;
  if (run.head_repository?.full_name !== repository) return 'parent repository does not match';
  if (run.head_branch !== 'main') return `parent branch is ${run.head_branch}`;
  if (!['push', 'workflow_dispatch'].includes(run.event)) return `parent event is ${run.event}`;
  if (String(run.run_attempt) !== String(attempt)) return 'parent run attempt does not match';
  if (run.status !== 'in_progress' && run.status !== 'queued') {
    return `parent run status is ${run.status}`;
  }

  // Other queued jobs can make the workflow appear queued while the dispatcher is running.
  for (let page = 1; ; page++) {
    const result = await repoApi(api, `actions/runs/${id}/attempts/${attempt}/jobs?per_page=100&page=${page}`);
    if (result.jobs.some(job => job.name === dispatcherJobName && job.status === 'in_progress')) return;
    if (result.jobs.length < 100) return 'Windows dispatcher job is not running in this attempt';
  }
}

async function queuedJob(api, runId, now) {
  const result = await repoApi(api, `actions/runs/${runId}/jobs`);
  return result.jobs.some(job => job.status === 'queued'
    && !job.runner_name && job.labels.includes('windows-latest')
    && now - Date.parse(job.created_at) >= queueThreshold);
}

async function windowsAvailable(api) {
  const groups = await api('orgs/songloft-org/actions/runner-groups?per_page=100');
  const group = groups.runner_groups.find(item => item.name === runnerGroup);
  if (group?.visibility !== 'selected' || !group.restricted_to_workflows
    || group.selected_workflows?.length !== 1
    || group.selected_workflows[0] !== `${repository}/.github/workflows/${workflow}@refs/heads/main`) {
    return false;
  }
  for (let page = 1; ; page++) {
    const result = await api(`orgs/songloft-org/actions/runner-groups/${group.id}/runners?per_page=100&page=${page}`);
    if (result.runners.some(runner => runner.status === 'online' && runner.busy === false
      && runner.labels.some(label => label.name === runnerLabel))) return true;
    if (result.runners.length < 100) return false;
  }
}

export async function dispatchBackup(api, { now = Date.now(), log = console.log } = {}) {
  const runs = await listBuilds(api);
  for (const hosted of runs) {
    const match = runPattern.exec(hosted.display_title);
    if (!match || match[3] !== 'hosted' || hosted.status === 'completed') continue;
    const [, id, attempt] = match;
    const backupTitle = runTitle(id, attempt, 'self-hosted');
    if (runs.some(run => run.display_title === backupTitle)) continue;
    if (!await queuedJob(api, hosted.id, now)) continue;
    if (await parentReleaseProblem(api, await getRun(api, id), id, attempt)) continue;
    if (!await windowsAvailable(api)) return false;
    if ((await listBuilds(api)).some(run => run.display_title === backupTitle)) continue;
    if (!await queuedJob(api, hosted.id, now)) continue;
    await launch(api, id, attempt, 'self-hosted');
    log(`Started Windows standby for Release ${id} attempt ${attempt}`);
    return true;
  }
  return false;
}

function releaseKey(id, attempt) {
  if (!/^\d+$/.test(id) || !/^\d+$/.test(attempt)) {
    throw new Error('Invalid Windows Bundle release run ID or attempt');
  }
  return `${id}.${attempt}`;
}

async function prepareRequest(path, env) {
  const request = {
    backend_sha: env.BACKEND_SHA,
    flutter_sha: env.FLUTTER_SHA,
    build_time: env.BUILD_TIME,
  };
  validateRequest(request, env.GITHUB_SHA);
  await writeFile(path, JSON.stringify(request));
}

function validateRequest(request, sha) {
  if (!/^[a-f0-9]{40}$/.test(request.backend_sha) || request.backend_sha !== sha
    || !/^[a-f0-9]{40}$/.test(request.flutter_sha)
    || !/^\d{4}-\d{2}-\d{2}_\d{2}:\d{2}:\d{2}$/.test(request.build_time)) {
    throw new Error('Invalid Windows Bundle request or release source SHA');
  }
}

export async function readRequest(api, id, attempt, path, output) {
  releaseKey(id, attempt);
  const parent = await getRun(api, id);
  const problem = await parentReleaseProblem(api, parent, id, attempt);
  if (problem) throw new Error(`Windows Bundle requires an active main Release: ${problem}`);
  const request = JSON.parse(await readFile(path, 'utf8'));
  validateRequest(request, parent.head_sha);
  const { backend_sha, flutter_sha, build_time } = request;
  await appendFile(output, `backend_sha=${backend_sha}\nflutter_sha=${flutter_sha}\nbuild_time=${build_time}\n`);
}

async function downloadPackage(api, token, runId, outputDir) {
  const result = await repoApi(api, `actions/runs/${runId}/artifacts?name=bundled-windows`);
  const [artifact] = result.artifacts;
  if (result.artifacts.length !== 1 || artifact.expired || !/^sha256:[a-f0-9]{64}$/.test(artifact.digest)) {
    throw new Error('Expected one non-expired Windows artifact with a SHA-256 digest');
  }

  const url = `https://api.github.com/repos/${repository}/actions/artifacts/${artifact.id}/zip`;
  const redirect = await fetch(url, {
    headers: { Authorization: `Bearer ${token}`, 'X-GitHub-Api-Version': '2026-03-10' },
    redirect: 'manual',
    signal: AbortSignal.timeout(30_000),
  });
  if (redirect.status !== 302) throw new Error(`Windows artifact download returned ${redirect.status}`);
  const response = await fetch(redirect.headers.get('location'), { signal: AbortSignal.timeout(180_000) });
  if (!response.ok) throw new Error(`Windows artifact storage returned ${response.status}`);

  const archivePath = join(outputDir, 'artifact.zip');
  const packagePath = join(outputDir, packageName);
  const pendingPath = join(outputDir, 'package.pending.zip');
  try {
    await pipeline(response.body, createWriteStream(archivePath));
    const digest = createHash('sha256');
    for await (const chunk of createReadStream(archivePath)) digest.update(chunk);
    if (`sha256:${digest.digest('hex')}` !== artifact.digest) throw new Error('Windows artifact digest mismatch');
    if (execFileSync('unzip', ['-Z1', archivePath], { encoding: 'utf8' }).trim() !== packageName) {
      throw new Error('Unexpected file in Windows artifact');
    }
    const output = await open(pendingPath, 'w');
    try {
      execFileSync('unzip', ['-p', archivePath, packageName], { stdio: ['ignore', output.fd, 'pipe'] });
    } finally {
      await output.close();
    }
    execFileSync('unzip', ['-tq', pendingPath]);
    const entries = execFileSync('unzip', ['-Z1', pendingPath], { encoding: 'utf8' }).trim().split(/\r?\n/);
    for (const name of ['songloft_flutter.exe', 'songloft-server.exe', 'webview_hit_test.exe', 'tools/ffmpeg.exe', 'tools/ffprobe.exe']) {
      if (!entries.includes(name)) throw new Error(`Windows package is missing ${name}`);
    }
    await rename(pendingPath, packagePath);
  } finally {
    await rm(archivePath, { force: true });
    await rm(pendingPath, { force: true });
  }
}

export async function collectBuild(api, id, attempt, outputDir, dispatcher, {
  download, pause = sleep, signal, log = console,
}) {
  releaseKey(id, attempt);
  await mkdir(outputDir, { recursive: true });
  const official = await launch(api, id, attempt, 'hosted');
  if (!Number.isSafeInteger(official?.workflow_run_id)) throw new Error('GitHub did not return the hosted run ID');
  const rejected = new Set();
  const until = Date.now() + 60 * 60_000;
  let candidates = [{ id: official.workflow_run_id }];
  try {
    while (Date.now() < until) {
      signal?.throwIfAborted();
      const hosted = await getRun(api, official.workflow_run_id);
      const standby = dispatcher && (await listBuilds(api)).find(run => run.display_title === runTitle(id, attempt, 'self-hosted')
        && String(run.actor?.id) === dispatcher);
      candidates = standby ? [hosted, standby] : [hosted];
      const successes = candidates.filter(run => run.conclusion === 'success' && !rejected.has(run.id));
      successes.sort((first, second) => Date.parse(first.updated_at) - Date.parse(second.updated_at));
      for (const run of successes) {
        try {
          await download(run.id, outputDir);
          log.log(`Accepted Windows artifact from Actions run ${run.id}`);
          return;
        } catch (error) {
          rejected.add(run.id);
          log.error(`Windows artifact from run ${run.id} failed verification: ${error.message}`);
        }
      }
      if (candidates.every(run => run.status === 'completed')) {
        throw new Error('No Windows Bundle build produced a valid package');
      }
      await pause(pollInterval, undefined, { signal });
    }
    throw new Error('Timed out waiting for a Windows Bundle');
  } finally {
    for (const run of candidates.filter(run => run.status !== 'completed')) {
      await repoApi(api, `actions/runs/${run.id}/cancel`, {})
        .catch(error => log.warn(`Could not cancel Windows build ${run.id}: ${error.message}`));
    }
  }
}

async function main([command, ...args], env) {
  if (command === 'write-request') return prepareRequest(args[0], env);
  if (command === 'dispatch-backup') {
    const token = execFileSync('gh', ['auth', 'token', '--hostname', 'github.com'], { encoding: 'utf8' }).trim();
    return dispatchBackup(makeApi(token));
  }
  if (!env.GH_TOKEN) throw new Error('GH_TOKEN is required');
  const api = makeApi(env.GH_TOKEN);
  if (command === 'read-request') return readRequest(api, ...args, env.GITHUB_OUTPUT);
  if (command === 'collect') {
    const controller = new AbortController();
    for (const signal of ['SIGTERM', 'SIGINT']) process.once(signal, () => controller.abort());
    return collectBuild(api, ...args, env.DISPATCHER_ACTOR_ID, {
      download: (run, output) => downloadPackage(api, env.GH_TOKEN, run, output),
      signal: controller.signal,
    });
  }
  throw new Error('Unknown Windows Bundle command');
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main(process.argv.slice(2), process.env).catch(error => {
    console.error(error.message);
    process.exitCode = 1;
  });
}
