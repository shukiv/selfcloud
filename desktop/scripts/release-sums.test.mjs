// SPDX-License-Identifier: AGPL-3.0-or-later
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import {
  appendFileSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  unlinkSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const sumsScript = fileURLToPath(new URL('./release-sums.sh', import.meta.url));
const tagScript = fileURLToPath(new URL('./release-tag-check.sh', import.meta.url));
const draftScript = fileURLToPath(new URL('./release-draft-check.sh', import.meta.url));

const commit = 'a'.repeat(40);

function runScript(script, args, env = {}) {
  return spawnSync('bash', [script, ...args], {
    encoding: 'utf8',
    env: { ...process.env, ...env },
  });
}

function hash(data) {
  return createHash('sha256').update(data).digest('hex');
}

function packageNames(version) {
  return [
    `selfcloud-desktop_${version}_linux_amd64.AppImage`,
    `selfcloud-desktop_${version}_linux_amd64.deb`,
    `selfcloud-desktop_${version}_windows_amd64.exe`,
    `selfcloud-desktop_${version}_windows_amd64_setup.exe`,
  ];
}

function packageBody(name) {
  return `${name}\n`;
}

function makePackageDir(version) {
  const dir = mkdtempSync(join(tmpdir(), 'selfcloud-release-sums-'));
  for (const name of packageNames(version)) {
    writeFileSync(join(dir, name), packageBody(name));
  }
  return dir;
}

function expectedSums(version, sha) {
  const lines = [`# selfcloud desktop release ${version} commit ${sha}`];
  for (const name of packageNames(version)) {
    lines.push(`${hash(packageBody(name))}  ${name}`);
  }
  return `${lines.join('\n')}\n`;
}

function withDir(dir, run) {
  try {
    run(dir);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test('writes the header and the four package hashes sorted by name', () => {
  const version = '1.2.3';
  const dir = makePackageDir(version);
  withDir(dir, () => {
    const result = runScript(sumsScript, [version, commit, dir]);

    assert.equal(result.status, 0, result.stderr);
    assert.deepEqual(readFileSync(join(dir, 'SHA256SUMS')), Buffer.from(expectedSums(version, commit)));

    const check = spawnSync('sha256sum', ['-c', 'SHA256SUMS'], { cwd: dir, encoding: 'utf8' });
    assert.equal(check.status, 0, check.stderr);
  });
});

test('replaces an old SHA256SUMS', () => {
  const version = '0.0.0';
  const dir = makePackageDir(version);
  withDir(dir, () => {
    writeFileSync(join(dir, 'SHA256SUMS'), 'stale\n');

    const result = runScript(sumsScript, [version, commit, dir]);

    assert.equal(result.status, 0, result.stderr);
    assert.deepEqual(readFileSync(join(dir, 'SHA256SUMS')), Buffer.from(expectedSums(version, commit)));
  });
});

for (const version of ['1.2.3-dev.4', '01.2.3', '1.02.3', '1.2.3.4', 'v1.2.3', '123456.0.0', '1.2']) {
  test(`refuses the version ${version}`, () => {
    const dir = makePackageDir('1.2.3');
    withDir(dir, () => {
      const result = runScript(sumsScript, [version, commit, dir]);

      assert.notEqual(result.status, 0);
      assert.match(result.stderr, /error: version .* is not a plain X\.Y\.Z without leading zeros/);
    });
  });
}

test('refuses a version field above 65535', () => {
  const dir = makePackageDir('1.2.3');
  withDir(dir, () => {
    const result = runScript(sumsScript, ['1.2.65536', commit, dir]);

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: version field 65536 is above 65535/);
  });
});

for (const sha of ['A'.repeat(40), 'a'.repeat(39), 'g'.repeat(40), 'a'.repeat(41)]) {
  test(`refuses the commit ${sha}`, () => {
    const dir = makePackageDir('1.2.3');
    withDir(dir, () => {
      const result = runScript(sumsScript, ['1.2.3', sha, dir]);

      assert.notEqual(result.status, 0);
      assert.match(result.stderr, /error: commit .* is not 40 lowercase hex digits/);
    });
  });
}

test('refuses a directory without one of the packages', () => {
  const dir = makePackageDir('1.2.3');
  withDir(dir, () => {
    unlinkSync(join(dir, packageNames('1.2.3')[2]));

    const result = runScript(sumsScript, ['1.2.3', commit, dir]);

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: the package .* is missing from /);
  });
});

test('refuses a directory with another file', () => {
  const dir = makePackageDir('1.2.3');
  withDir(dir, () => {
    writeFileSync(join(dir, 'notes.txt'), 'extra\n');

    const result = runScript(sumsScript, ['1.2.3', commit, dir]);

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: .* contains an unexpected entry: notes\.txt/);
  });
});

function git(repo, args) {
  return execFileSync('git', ['-C', repo, ...args], { encoding: 'utf8', stdio: 'pipe' }).trim();
}

function commitEmpty(repo, message) {
  execFileSync('git', [
    '-C', repo,
    '-c', 'user.email=test@example.com',
    '-c', 'user.name=Test',
    'commit', '-q', '--allow-empty', '-m', message,
  ], { stdio: 'pipe' });
}

function makeRepo() {
  const repo = mkdtempSync(join(tmpdir(), 'selfcloud-release-tag-'));
  execFileSync('git', ['-C', repo, 'init', '-q']);
  commitEmpty(repo, 'init');
  git(repo, ['update-ref', 'refs/remotes/origin/main', git(repo, ['rev-parse', 'HEAD'])]);
  return repo;
}

function withRepo(run) {
  const repo = makeRepo();
  try {
    run(repo);
  } finally {
    rmSync(repo, { recursive: true, force: true });
  }
}

test('accepts a tag on a main commit and prints the version', () => {
  withRepo((repo) => {
    git(repo, ['tag', 'v1.2.3']);
    const sha = git(repo, ['rev-parse', 'HEAD']);

    const result = runScript(tagScript, [repo], { TAG: 'v1.2.3', SHA: sha });

    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, '1.2.3\n');
  });
});

test('refuses a commit that is not on main', () => {
  withRepo((repo) => {
    git(repo, ['checkout', '-q', '-b', 'side']);
    commitEmpty(repo, 'side');
    git(repo, ['tag', 'v1.3.0']);
    const sha = git(repo, ['rev-parse', 'HEAD']);

    const result = runScript(tagScript, [repo], { TAG: 'v1.3.0', SHA: sha });

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /The release commit must be on main/);
  });
});

test('refuses a computed version that differs from the tag', () => {
  withRepo((repo) => {
    git(repo, ['tag', 'v1.2.3']);
    const sha = git(repo, ['rev-parse', 'HEAD']);

    const result = runScript(tagScript, [repo], { TAG: 'v1.2.4', SHA: sha });

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: the packages would be version 1\.2\.3 but the tag is v1\.2\.4/);
  });
});

for (const tag of ['v1.2', 'v01.2.3', '1.2.3', 'v1.2.3-dev.1', 'v1.2.3.4']) {
  test(`refuses the tag ${tag}`, () => {
    withRepo((repo) => {
      const sha = git(repo, ['rev-parse', 'HEAD']);

      const result = runScript(tagScript, [repo], { TAG: tag, SHA: sha });

      assert.notEqual(result.status, 0);
      assert.match(result.stderr, /error: tag .* is not vX\.Y\.Z/);
    });
  });
}

test('refuses a tag version field above 65535', () => {
  withRepo((repo) => {
    const sha = git(repo, ['rev-parse', 'HEAD']);

    const result = runScript(tagScript, [repo], { TAG: 'v1.2.65536', SHA: sha });

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: tag v1\.2\.65536 has a version field above 65535/);
  });
});

test('refuses a release commit that is not 40 lowercase hex digits', () => {
  withRepo((repo) => {
    const result = runScript(tagScript, [repo], { TAG: 'v1.2.3', SHA: 'A'.repeat(40) });

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: commit .* is not 40 lowercase hex digits/);
  });
});

function makeReleaseDir(version, sha) {
  const dir = makePackageDir(version);
  const result = runScript(sumsScript, [version, sha, dir]);
  assert.equal(result.status, 0, result.stderr);
  return dir;
}

test('accepts the draft set and prints the five file names', () => {
  const version = '1.2.3';
  const dir = makeReleaseDir(version, commit);
  withDir(dir, () => {
    const result = runScript(draftScript, [`v${version}`, commit, dir]);

    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, [...packageNames(version), 'SHA256SUMS'].join('\n') + '\n');
  });
});

test('refuses an extra file in the draft set', () => {
  const version = '1.2.3';
  const dir = makeReleaseDir(version, commit);
  withDir(dir, () => {
    writeFileSync(join(dir, 'notes.txt'), 'extra\n');

    const result = runScript(draftScript, [`v${version}`, commit, dir]);

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: .* must hold exactly five files but holds 6/);
  });
});

test('refuses a missing package in the draft set', () => {
  const version = '1.2.3';
  const dir = makeReleaseDir(version, commit);
  withDir(dir, () => {
    unlinkSync(join(dir, packageNames(version)[1]));

    const result = runScript(draftScript, [`v${version}`, commit, dir]);

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: .* must hold exactly five files but holds 4/);
  });
});

test('refuses a header line for another commit', () => {
  const version = '1.2.3';
  const dir = makeReleaseDir(version, commit);
  withDir(dir, () => {
    const other = 'b'.repeat(40);
    const result = runScript(draftScript, [`v${version}`, other, dir]);

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: the first line of SHA256SUMS is .*, not # selfcloud desktop release 1\.2\.3 commit b{40}/);
  });
});

test('refuses a package that no longer matches SHA256SUMS', () => {
  const version = '1.2.3';
  const dir = makeReleaseDir(version, commit);
  withDir(dir, () => {
    appendFileSync(join(dir, packageNames(version)[0]), 'tampered\n');

    const result = runScript(draftScript, [`v${version}`, commit, dir]);

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /FAILED|failed/);
  });
});

test('refuses a SHA256SUMS with an extra line', () => {
  const version = '1.2.3';
  const dir = makeReleaseDir(version, commit);
  withDir(dir, () => {
    appendFileSync(join(dir, 'SHA256SUMS'), `${hash('x')}  extra.txt\n`);

    const result = runScript(draftScript, [`v${version}`, commit, dir]);

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: SHA256SUMS has 6 lines, not five/);
  });
});

for (const tag of ['v1.2', 'v01.2.3', '1.2.3']) {
  test(`refuses the draft tag ${tag}`, () => {
    const version = '1.2.3';
    const dir = makeReleaseDir(version, commit);
    withDir(dir, () => {
      const result = runScript(draftScript, [tag, commit, dir]);

      assert.notEqual(result.status, 0);
      assert.match(result.stderr, /error: tag .* is not vX\.Y\.Z/);
    });
  });
}

test('refuses a draft commit that is not 40 lowercase hex digits', () => {
  const version = '1.2.3';
  const dir = makeReleaseDir(version, commit);
  withDir(dir, () => {
    const result = runScript(draftScript, [`v${version}`, 'A'.repeat(40), dir]);

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: commit .* is not 40 lowercase hex digits/);
  });
});
