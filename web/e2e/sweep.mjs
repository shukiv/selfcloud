// SPDX-License-Identifier: AGPL-3.0-or-later

import { readdir, readFile, rm, stat } from 'node:fs/promises';
import { join } from 'node:path';

const SIX_HOURS = 6 * 60 * 60 * 1000;

function procStartTime(text) {
  const end = text.lastIndexOf(')');
  if (end < 0) return null;
  const fields = text.slice(end + 1).trim().split(/\s+/);
  const startTime = Number(fields[19]);
  return Number.isSafeInteger(startTime) && startTime > 0 ? startTime : null;
}

async function readStartTime(pid) {
  return procStartTime(await readFile(`/proc/${pid}/stat`, 'utf8'));
}

export async function procIsOurs() {
  try {
    const text = await readFile('/proc/self/stat', 'utf8');
    const match = /^(\d+)\s+\(/.exec(text);
    return match !== null && Number(match[1]) === process.pid;
  } catch {
    return false;
  }
}

function report(log, message, error) {
  log(`${message}: ${error?.message ?? error}`);
}

// sweepStaleRuns removes old e2e directories only when their owner is gone or is not this runner.
export async function sweepStaleRuns(root, { now = Date.now(), log = console.log, kill = process.kill, procIsOurs: checkProcIsOurs = procIsOurs } = {}) {
  if (!(await checkProcIsOurs())) {
    log('e2e stale-run sweep skipped: /proc belongs to another pid namespace');
    return [];
  }
  let entries;
  try {
    entries = await readdir(root, { withFileTypes: true });
  } catch (e) {
    report(log, `could not read e2e temp root ${root}; skipping sweep`, e);
    return [];
  }
  const swept = [];
  for (const entry of entries) {
    if (!entry.isDirectory() || !entry.name.startsWith('selfcloud-e2e-')) continue;
    const dir = join(root, entry.name);
    let runInfo;
    try {
      runInfo = (await readFile(join(dir, 'run.pid'), 'utf8')).trim().split('\n');
    } catch (e) {
      if (e?.code !== 'ENOENT') {
        report(log, `could not read e2e run owner in ${dir}; skipping directory`, e);
        continue;
      }
      let info;
      try {
        info = await stat(dir);
      } catch (statError) {
        report(log, `could not inspect e2e directory ${dir}; skipping directory`, statError);
        continue;
      }
      if (now - info.mtimeMs < SIX_HOURS) continue;
    }

    if (runInfo) {
      const pid = Number(runInfo[0]);
      const savedStartTime = Number(runInfo[1]);
      const script = runInfo[2];
      if (!Number.isSafeInteger(pid) || pid <= 0 || !Number.isSafeInteger(savedStartTime) || !script) continue;
      let actualStartTime;
      try {
        actualStartTime = await readStartTime(pid);
      } catch (e) {
        if (e?.code !== 'ENOENT' && e?.code !== 'ESRCH') {
          report(log, `could not check e2e run owner ${pid} (${script}); skipping directory`, e);
          continue;
        }
      }
      if (actualStartTime === savedStartTime) {
        log(`preserving live e2e run ${pid} (${script})`);
        continue;
      }
    }

    let pids;
    try {
      pids = await readdir('/proc');
    } catch (e) {
      report(log, `could not read /proc while sweeping ${dir}; skipping directory`, e);
      continue;
    }
    const marker = `--user-data-dir=${dir}/`;
    let killFailed = false;
    let inspectFailed = false;
    for (const name of pids) {
      if (!/^\d+$/.test(name)) continue;
      let args;
      try {
        args = (await readFile(`/proc/${name}/cmdline`, 'utf8')).split('\0').filter(Boolean);
      } catch (e) {
        if (e?.code !== 'ENOENT' && e?.code !== 'ESRCH') {
          report(log, `could not inspect process ${name} while sweeping ${dir}; skipping directory`, e);
          inspectFailed = true;
        }
        continue;
      }
      if (!args.some((arg) => arg.includes(marker))) continue;
      try {
        kill(Number(name), 'SIGKILL');
      } catch (e) {
        if (e?.code !== 'ESRCH') {
          report(log, `could not kill browser process ${name} for ${dir}; skipping directory`, e);
          killFailed = true;
        }
      }
    }
    if (killFailed || inspectFailed) continue;
    try {
      await rm(dir, { recursive: true, force: true });
    } catch (e) {
      report(log, `could not remove stale e2e directory ${dir}; skipping directory`, e);
      continue;
    }
    log(`swept stale e2e directory ${dir}`);
    swept.push(dir);
  }
  return swept;
}
