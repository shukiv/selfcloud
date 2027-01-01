// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice sof1 (decision 289). Run as the member in run.mjs or alone with SELFCLOUD_E2E_ONLY=sof1.
// Fail two logout requests before either reaches the server. Close leaves the account usable, and Try again
// sends a third request that ends the session. Sign the member back in for the sections that follow.
export async function sof1Checks(h, { page, base, MEMBER }) {
  const before = page.errors.length;
  const me = () => page.evaluate(`fetch('/api/v1/me', { credentials: 'same-origin' }).then((r) => r.status)`);
  const dialog = `document.querySelector('[role="dialog"]')?.textContent.includes('You are still signed in')`;
  const signOut = async () => {
    await h.clickOn(page, '[data-testid="account-menu"]');
    await h.clickOn(page, '.ant-dropdown-menu-item[data-menu-id$="-signout"]');
    await page.waitFor(dialog);
  };

  let attempts = 0;
  const onPaused = ({ requestId }) => {
    const reply = ++attempts <= 2
      ? page.send('Fetch.failRequest', { requestId, errorReason: 'ConnectionFailed' })
      : page.send('Fetch.continueRequest', { requestId });
    return reply.catch(() => page.send('Fetch.continueRequest', { requestId }).catch(() => undefined));
  };
  page.on('Fetch.requestPaused', onPaused);
  try {
    await page.goto(base + '/files');
    await page.waitFor(`!!document.querySelector('[data-testid="browser-toolbar"]')`, 15000);
    await page.send('Fetch.enable', { patterns: [{ urlPattern: '*/api/v1/auth/logout*', requestStage: 'Request' }] });
    await signOut();
    h.check(attempts === 1 && await page.evaluate(`location.pathname !== '/login'`),
      'the first failed sign-out shows the dialog and stays on the page');
    h.check(await me() === 200, 'the member is still signed in on the server');

    await h.clickButton(page, 'Close');
    await page.waitFor(`!(${dialog})`);
    // Trash reads its listing on every visit. A direct fetch alone would bypass the sign-out guard.
    const start = page.sent.length;
    await h.clickNav(page, 'Trash');
    await page.waitFor(`location.pathname === '/trash' && !!document.querySelector('.trash-item, .item-list .empty')`);
    h.check(page.sent.slice(start).some((r) => r.method === 'GET' && r.url.startsWith(base + '/api/v1/trash?')),
      'the app can request and show the trash listing after Close');

    await signOut();
    h.check(attempts === 2, 'a second failed sign-out shows the dialog again');
    await h.clickButton(page, 'Try again');
    await page.waitFor(`location.pathname === '/login' && !!document.getElementById('login-email')`, 15000);
    h.check(attempts === 3 && await me() === 401, 'Try again signs out on the server and opens sign-in');
    await h.signIn(page, MEMBER);
  } finally {
    page.off('Fetch.requestPaused', onPaused);
    await page.send('Fetch.disable').catch(() => undefined);
    // Match the failed request itself, never a logout mentioned in another error's recent requests.
    const added = page.errors.slice(before);
    const kept = added.filter((line) => !(line.startsWith('log(network):') &&
      line.includes(`net::ERR_CONNECTION_FAILED ${base}/api/v1/auth/logout [after:`)));
    page.errors.splice(before, added.length, ...kept);
    h.check(kept.length === 0, `sof1 logs no other console errors or content-policy violations (${kept.join(' | ') || 'none'})`);
  }
}
