// SPDX-License-Identifier: AGPL-3.0-or-later

import { test } from 'node:test';
import { spawn } from 'node:child_process';
import assert from 'node:assert/strict';
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { procIsOurs, sweepStaleRuns } from './sweep.mjs';

const procNamespaceSkip = await procIsOurs() ? false : '/proc belongs to another pid namespace';

function startTime(stat) {
  return stat.slice(stat.lastIndexOf(')') + 1).trim().split(/\s+/)[19];
}

async function waitForSpawn(child) {
  if (child.pid) return;
  await new Promise((resolve, reject) => {
    child.once('spawn', resolve);
    child.once('error', reject);
  });
}

function browserStub(dir) {
  return spawn(process.execPath, ['-e', 'setInterval(() => {}, 1000)', '--', `--user-data-dir=${join(dir, 'chrome-profile')}`], { stdio: 'ignore' });
}

async function stop(child) {
  if (!child?.pid || child.exitCode !== null || child.signalCode !== null) return;
  child.kill('SIGKILL');
  await new Promise((resolve) => child.once('exit', resolve));
}

test('the stale-run sweep preserves a relative-path run from another cwd and its browser', { skip: procNamespaceSkip }, async () => {
  const root = await mkdtemp(join(tmpdir(), 'sweep-relative-'));
  const otherCwd = join(root, 'other-worktree');
  const script = join(otherCwd, 'e2e', 'run.mjs');
  let run;
  let browser;
  try {
    await mkdir(join(otherCwd, 'e2e'), { recursive: true });
    const runDir = join(root, 'selfcloud-e2e-live');
    await mkdir(runDir);
    await writeFile(script, 'setInterval(() => {}, 1000);\n');
    run = spawn(process.execPath, ['e2e/run.mjs'], { cwd: otherCwd, stdio: 'ignore' });
    await waitForSpawn(run);
    browser = browserStub(runDir);
    await waitForSpawn(browser);
    const stat = await readFile(`/proc/${run.pid}/stat`, 'utf8');
    await writeFile(join(runDir, 'run.pid'), `${run.pid}\n${startTime(stat)}\n${script}\n`);

    const swept = await sweepStaleRuns(root, { log: () => {} });
    assert.deepEqual(swept, []);
    assert.ok(await readFile(join(runDir, 'run.pid')));
    assert.doesNotThrow(() => process.kill(browser.pid, 0));
  } finally {
    await stop(browser);
    await stop(run);
    await rm(root, { recursive: true, force: true });
  }
});

test('the stale-run sweep treats a reused pid with a different start time as dead', { skip: procNamespaceSkip }, async () => {
  const root = await mkdtemp(join(tmpdir(), 'sweep-reused-pid-'));
  let browser;
  try {
    const dir = join(root, 'selfcloud-e2e-reused');
    await mkdir(dir);
    browser = browserStub(dir);
    await waitForSpawn(browser);
    const stat = await readFile('/proc/self/stat', 'utf8');
    await writeFile(join(dir, 'run.pid'), `${process.pid}\n${Number(startTime(stat)) + 1}\nrun.mjs\n`);
    const browserExit = new Promise((resolve) => browser.once('exit', resolve));

    const swept = await sweepStaleRuns(root, { log: () => {} });
    assert.deepEqual(swept, [dir]);
    await browserExit;
    assert.ok(!(await readdir(root)).includes('selfcloud-e2e-reused'));
  } finally {
    await stop(browser);
    await rm(root, { recursive: true, force: true });
  }
});

test('a browser kill error is logged and does not stop sweeping the next directory', { skip: procNamespaceSkip }, async () => {
  const root = await mkdtemp(join(tmpdir(), 'sweep-kill-error-'));
  const browsers = [];
  const browserDirs = new Map();
  try {
    const dirs = ['selfcloud-e2e-first', 'selfcloud-e2e-second'].map((name) => join(root, name));
    await Promise.all(dirs.map((dir) => mkdir(dir)));
    for (const dir of dirs) {
      await writeFile(join(dir, 'run.pid'), '99999999\n1\nrun.mjs\n');
      const browser = browserStub(dir);
      await waitForSpawn(browser);
      browsers.push(browser);
      browserDirs.set(browser.pid, dir);
    }
    const messages = [];
    let firstKill = true;
    let failedPid;
    const exits = new Map(browsers.map((browser) => [browser.pid, new Promise((resolve) => browser.once('exit', resolve))]));
    const swept = await sweepStaleRuns(root, {
      log: (message) => messages.push(message),
      kill: (pid, signal) => {
        if (firstKill) {
          firstKill = false;
          failedPid = pid;
          const error = new Error('permission denied');
          error.code = 'EPERM';
          throw error;
        }
        process.kill(pid, signal);
      },
    });

    assert.ok(messages.some((message) => message.includes('EPERM') || message.includes('permission denied')));
    assert.equal(swept.length, 1);
    assert.ok((await readdir(root)).length === 1);
    await Promise.all([...exits].filter(([pid]) => pid !== failedPid).map(([, exit]) => exit));
    assert.doesNotThrow(() => process.kill(failedPid, 0));
    assert.ok((await readdir(root)).includes(browserDirs.get(failedPid).split('/').at(-1)));
  } finally {
    await Promise.all(browsers.map(stop));
    await rm(root, { recursive: true, force: true });
  }
});

test('the stale-run sweep skips when /proc belongs to another pid namespace', async () => {
  const root = await mkdtemp(join(tmpdir(), 'sweep-other-namespace-'));
  try {
    const dir = join(root, 'selfcloud-e2e-stale');
    await mkdir(dir);
    await writeFile(join(dir, 'run.pid'), '99999999\n1\nrun.mjs\n');
    const messages = [];
    const swept = await sweepStaleRuns(root, {
      procIsOurs: async () => false,
      log: (message) => messages.push(message),
    });

    assert.deepEqual(swept, []);
    assert.deepEqual(messages, ['e2e stale-run sweep skipped: /proc belongs to another pid namespace']);
    assert.ok((await readdir(root)).includes('selfcloud-e2e-stale'));
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
