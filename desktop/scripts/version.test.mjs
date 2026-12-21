// SPDX-License-Identifier: AGPL-3.0-or-later
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const versionSh = fileURLToPath(new URL('./version.sh', import.meta.url));

function git(repo, args) {
  return execFileSync('git', ['-C', repo, ...args], { stdio: 'pipe' });
}

function commit(repo, message) {
  execFileSync('git', [
    '-C', repo,
    '-c', 'user.email=test@example.com',
    '-c', 'user.name=Test',
    'commit', '-q', '--allow-empty', '-m', message,
  ], { stdio: 'pipe' });
}

function makeRepo(tag) {
  const repo = mkdtempSync(join(tmpdir(), 'selfcloud-version-'));
  git(repo, ['init', '-q']);
  commit(repo, 'init');
  git(repo, ['tag', tag]);
  return repo;
}

function runBash(script, env) {
  return spawnSync('bash', ['-c', script], {
    encoding: 'utf8',
    env: { ...process.env, VERSION_SH: versionSh, ...env },
  });
}

function withRepo(tag, run) {
  const repo = makeRepo(tag);
  try {
    run(repo);
  } finally {
    rmSync(repo, { recursive: true, force: true });
  }
}

function packageVersion(repo) {
  return runBash('source "$VERSION_SH"\ndesktop_set_package_version "$REPO"', { REPO: repo });
}

test('builds dev and Windows versions from a tag with two commits', () => {
  withRepo('v1.2.3', (repo) => {
    commit(repo, 'one');
    commit(repo, 'two');

    const result = packageVersion(repo);

    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, '1.2.3-dev.2\t1.2.3.2\n');
  });
});

test('rejects a Windows version field above 65535', () => {
  withRepo('v1.2.65536', (repo) => {
    const result = packageVersion(repo);

    assert.notEqual(result.status, 0);
    assert.match(
      result.stderr,
      /error: version field 65536 is above 65535, which a Windows version cannot hold/,
    );
  });
});

test('accepts a Windows version field of exactly 65535', () => {
  withRepo('v65535.0.0', (repo) => {
    const result = packageVersion(repo);

    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, '65535.0.0\t65535.0.0.0\n');
  });
});

function checkDependency(packageName, depends) {
  return runBash(
    'source "$VERSION_SH"\ndesktop_require_shlib_dependency "$PACKAGE" "$DEPENDS"',
    { PACKAGE: packageName, DEPENDS: depends },
  );
}

test('accepts runtime dependencies that name the packages with versions', () => {
  const depends = 'libc6 (>= 2.34), libgtk-3-0 (>= 3.21.5), libwebkit2gtk-4.1-0 (>= 2.39.91)';

  assert.equal(checkDependency('libgtk-3-0', depends).status, 0);
  assert.equal(checkDependency('libwebkit2gtk-4.1-0', depends).status, 0);
});

test('rejects runtime dependencies without WebKitGTK', () => {
  const result = checkDependency('libwebkit2gtk-4.1-0', 'libc6 (>= 2.34), libgtk-3-0 (>= 3.21.5)');

  assert.notEqual(result.status, 0);
  assert.match(
    result.stderr,
    /error: dpkg-shlibdeps found no libwebkit2gtk-4.1-0; the app must link GTK 3 and WebKitGTK 4.1 directly/,
  );
});

test('does not accept a development package for the runtime name', () => {
  const result = checkDependency('libgtk-3-0', 'libgtk-3-0-dev, libwebkit2gtk-4.1-0');

  assert.notEqual(result.status, 0);
  assert.match(
    result.stderr,
    /error: dpkg-shlibdeps found no libgtk-3-0; the app must link GTK 3 and WebKitGTK 4.1 directly/,
  );
});
