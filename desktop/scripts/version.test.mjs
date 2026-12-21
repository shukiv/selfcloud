// SPDX-License-Identifier: AGPL-3.0-or-later
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { appendFileSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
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

test('rejects a version field longer than 5 digits before it can overflow', () => {
  withRepo('v99999999999999999999.0.0', (repo) => {
    const result = packageVersion(repo);

    assert.notEqual(result.status, 0);
    assert.match(
      result.stderr,
      /error: version field 99999999999999999999 is longer than 5 digits, which a Windows version cannot hold/,
    );
  });
});

test('rejects a working tree with changes to tracked files', () => {
  withRepo('v1.0.0', (repo) => {
    writeFileSync(join(repo, 'tracked.txt'), 'one\n');
    git(repo, ['add', 'tracked.txt']);
    commit(repo, 'tracked');
    writeFileSync(join(repo, 'untracked.txt'), 'ignored\n');
    const cleanResult = runBash('source "$VERSION_SH"\ndesktop_require_clean_tree "$REPO"', { REPO: repo });
    assert.equal(cleanResult.status, 0, cleanResult.stderr);

    appendFileSync(join(repo, 'tracked.txt'), 'two\n');
    const dirtyResult = runBash('source "$VERSION_SH"\ndesktop_require_clean_tree "$REPO"', { REPO: repo });
    assert.notEqual(dirtyResult.status, 0);
    assert.match(dirtyResult.stderr, /error: the working tree in .* has changes to tracked files; commit them before packaging/);
  });
});

test('rejects SOURCE_DATE_EPOCH that differs from the HEAD commit time', () => {
  withRepo('v1.0.0', (repo) => {
    const commitEpoch = git(repo, ['log', '-1', '--format=%ct']).toString().trim();
    const mismatch = String(Number(commitEpoch) - 1);

    const result = runBash('source "$VERSION_SH"\ndesktop_source_date_epoch "$REPO"', {
      REPO: repo,
      SOURCE_DATE_EPOCH: mismatch,
    });

    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /error: SOURCE_DATE_EPOCH is .* but HEAD was committed at .*; unset it to package this commit/);
  });
});

test('accepts SOURCE_DATE_EPOCH set to the HEAD commit time', () => {
  withRepo('v1.0.0', (repo) => {
    const commitEpoch = git(repo, ['log', '-1', '--format=%ct']).toString().trim();

    const result = runBash('source "$VERSION_SH"\ndesktop_source_date_epoch "$REPO"', {
      REPO: repo,
      SOURCE_DATE_EPOCH: commitEpoch,
    });

    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, `${commitEpoch}\n`);
  });
});

test('desktop_export_source_date_epoch stops a set -e script on a mismatch', () => {
  withRepo('v1.0.0', (repo) => {
    const commitEpoch = git(repo, ['log', '-1', '--format=%ct']).toString().trim();
    const mismatch = String(Number(commitEpoch) - 1);

    const result = runBash(
      'set -euo pipefail\nsource "$VERSION_SH"\ndesktop_export_source_date_epoch "$REPO"\necho reached',
      { REPO: repo, SOURCE_DATE_EPOCH: mismatch },
    );

    assert.notEqual(result.status, 0);
    assert.doesNotMatch(result.stdout, /reached/);
    assert.match(result.stderr, /error: SOURCE_DATE_EPOCH is .* but HEAD was committed at .*; unset it to package this commit/);
  });
});

test('desktop_export_source_date_epoch exports the HEAD time when unset or matching', () => {
  withRepo('v1.0.0', (repo) => {
    const commitEpoch = git(repo, ['log', '-1', '--format=%ct']).toString().trim();
    const script = 'set -euo pipefail\nunset SOURCE_DATE_EPOCH\nsource "$VERSION_SH"\ndesktop_export_source_date_epoch "$REPO"\nprintf "%s\\n" "$SOURCE_DATE_EPOCH"';

    const unsetResult = runBash(script, { REPO: repo });
    assert.equal(unsetResult.status, 0, unsetResult.stderr);
    assert.equal(unsetResult.stdout, `${commitEpoch}\n`);

    const matchingResult = runBash(script, { REPO: repo, SOURCE_DATE_EPOCH: commitEpoch });
    assert.equal(matchingResult.status, 0, matchingResult.stderr);
    assert.equal(matchingResult.stdout, `${commitEpoch}\n`);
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
