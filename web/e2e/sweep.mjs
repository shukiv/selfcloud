// SPDX-License-Identifier: AGPL-3.0-or-later

import { readdir, readFile, rm, stat } from 'node:fs/promises';
import { basename, join, resolve } from 'node:path';

const SIX_HOURS = 6 * 60 * 60 * 1000;

function procArgs(text) {
  return text.split('\0').filter(Boolean);
}

async function readProc(pid) {
  try {
    return procArgs(await readFile(`/proc/${pid}/cmdline`, 'utf8'));
  } catch {
    return null;
  }
}

function isNodeRun(args, script) {
  return args?.length >= 2 && basename(args[0]) === 'node' && resolve(args[1]) === resolve(script);
}

// sweepStaleRuns removes old e2e directories only when their owner is gone or is not this runner.
export async function sweepStaleRuns(root, { now = Date.now(), log = console.log } = {}) {
  let entries;
  try {
    entries = await readdir(root, { withFileTypes: true });
  } catch (e) {
    if (e?.code === 'ENOENT') return [];
    throw e;
  }
  const swept = [];
  for (const entry of entries) {
    if (!entry.isDirectory() || !entry.name.startsWith('selfcloud-e2e-')) continue;
    const dir = join(root, entry.name);
    let runInfo;
    try {
      runInfo = (await readFile(join(dir, 'run.pid'), 'utf8')).trim().split('\n');
    } catch (e) {
      if (e?.code !== 'ENOENT') continue;
      const info = await stat(dir).catch(() => null);
      if (!info || now - info.mtimeMs < SIX_HOURS) continue;
    }

    if (runInfo) {
      const pid = Number(runInfo[0]);
      const script = runInfo[1];
      if (!Number.isSafeInteger(pid) || pid <= 0 || !script) continue;
      const args = await readProc(pid);
      if (isNodeRun(args, script)) continue;
    }

    let pids;
    try {
      pids = await readdir('/proc');
    } catch {
      continue;
    }
    const marker = `--user-data-dir=${dir}/`;
    for (const name of pids) {
      if (!/^\d+$/.test(name)) continue;
      const args = await readProc(name);
      if (!args?.some((arg) => arg.includes(marker))) continue;
      try {
        process.kill(Number(name), 'SIGKILL');
      } catch (e) {
        if (e?.code !== 'ESRCH') throw e;
      }
    }
    await rm(dir, { recursive: true, force: true });
    log(`swept stale e2e directory ${dir}`);
    swept.push(dir);
  }
  return swept;
}
