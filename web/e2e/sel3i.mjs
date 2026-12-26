// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice sel3i: a mouse user sees the type icon of every file and folder with no hover; only the empty selection circle is
// hidden while idle. A mouse's browser, no hover, in list view and in grid view: the icon's opacity multiplied through every
// ancestor is above 0 and its box has a size; then a hovered row shows its empty circle, and moving away hides it again.
const q = (v) => JSON.stringify(v);

// VISIBLE reads the first n type icons of a view: the opacity through every ancestor, and the box.
const visible = (view, n) => `(() => {
  const view = ${q(view)};
  const rows = [...document.querySelectorAll(view === 'list' ? '.files-list tbody tr[data-id]' : '.files-grid [data-id][role="option"]')].slice(0, ${n});
  return rows.map((row) => {
    const icon = view === 'list' ? row.querySelector('.row-icon') : row.querySelector('button.row-mark').parentElement.querySelector('svg, img');
    if (!icon) return { name: row.getAttribute('aria-label'), found: false };
    let op = 1;
    for (let x = icon; x; x = x.parentElement) op *= Number(getComputedStyle(x).opacity);
    const b = icon.getBoundingClientRect();
    return { name: row.getAttribute('aria-label'), found: true, opacity: op, w: b.width, h: b.height };
  });
})()`;

// circle reads the empty circle of the item at this index: its computed opacity through its ancestors.
const circle = (view, i) => `(() => {
  const row = [...document.querySelectorAll(${q(view === 'list' ? '.files-list tbody tr[data-id]' : '.files-grid [data-id][role="option"]')})][${i}];
  const c = row && row.querySelector('button.row-mark .empty-circle');
  if (!c) return null;
  let op = 1;
  for (let x = c; x; x = x.parentElement) op *= Number(getComputedStyle(x).opacity);
  return op;
})()`;

const centreOfItem = (page, view, i) =>
  page.evaluate(`(() => { const row = [...document.querySelectorAll(${q(view === 'list' ? '.files-list tbody tr[data-id]' : '.files-grid [data-id][role="option"]')})][${i}]; row.scrollIntoView({ block: 'center' }); const b = row.getBoundingClientRect(); return { x: b.left + b.width / 2, y: b.top + b.height / 2 }; })()`);

const moveTo = (page, at) => page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: at.x, y: at.y, button: 'none', buttons: 0 });

export async function sel3iChecks(h, { page, base, accountKey, teamA }) {
  const { check, api, rawPut, navigateTo } = h;
  const suffix = Date.now().toString(36);
  const folderName = `sel3i ${suffix}`;
  const names = [`sel3i-a-${suffix}.txt`, `sel3i-b-${suffix}.png`, `sel3i-c-${suffix}.pdf`];
  const made = await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: `/${folderName}`, parents: false });
  try {
    await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: `/${folderName}/sel3i-sub-${suffix}`, parents: false });
    for (const name of names) await rawPut(base, `/api/v1/folders/${teamA}/files?path=${encodeURIComponent(`/${folderName}/${name}`)}`, accountKey, `${name}\n`);
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
    await navigateTo(page, `/files/${teamA}/${made.id}`);
    const toggle = `document.querySelector('[data-testid="view-toggle"]')`;
    await page.waitFor(`!!${toggle}?.dataset.view`, 10000);
    for (const view of ['list', 'grid']) {
      // The toggle names the view it switches to.
      await page.evaluate(`(() => { const b = ${toggle}; if (b.dataset.view === ${q(view)}) b.click(); })()`);
      const rowsSel = view === 'list' ? '.files-list tbody tr[data-id]' : '.files-grid [data-id][role="option"]';
      await page.waitFor(`document.querySelectorAll(${q(rowsSel)}).length === ${names.length + 1}`, 15000);
      // No hover: the pointer is off the list.
      await moveTo(page, { x: 2, y: 2 });
      await page.waitFor(`!document.querySelector(${q(rowsSel)} + ':hover')`, 5000);
      const icons = await page.evaluate(visible(view, 4));
      check(icons.length === 4, `${view}: four items are listed (${icons.length})`);
      for (const ic of icons) {
        check(ic.found && ic.opacity > 0 && ic.w > 0 && ic.h > 0, `${view}: ${ic.name}'s type icon is visible with no hover (${JSON.stringify(ic)})`);
      }
      const idle = await page.evaluate(circle(view, 0));
      check(idle === 0, `${view}: the empty circle is hidden while idle (opacity ${idle})`);
      await moveTo(page, await centreOfItem(page, view, 0));
      await page.waitFor(`${circle(view, 0)} === 1`, 5000).catch(() => undefined);
      const hover = await page.evaluate(circle(view, 0));
      check(hover === 1, `${view}: the empty circle shows on hover (opacity ${hover})`);
      const stillIcon = (await page.evaluate(visible(view, 1)))[0];
      check(stillIcon.found && stillIcon.opacity > 0, `${view}: the icon stays visible on hover (${JSON.stringify(stillIcon)})`);
      await moveTo(page, { x: 2, y: 2 });
      await page.waitFor(`${circle(view, 0)} === 0`, 5000).catch(() => undefined);
      const after = await page.evaluate(circle(view, 0));
      check(after === 0, `${view}: the empty circle hides again when the pointer leaves (opacity ${after})`);
    }
    // The browser keeps the view it was left in; the sections after this one look for the list's rows.
    await page.evaluate(`(() => { const b = ${toggle}; if (b.dataset.view === 'list') b.click(); })()`);
  } finally {
    if (made?.id) await api(base, 'DELETE', `/api/v1/nodes/${made.id}?permanent=true`, accountKey).catch(() => undefined);
  }
}
