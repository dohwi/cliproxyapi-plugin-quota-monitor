#!/usr/bin/env node
// Locked Codex/Claude secondary quotas; SCREENSHOT_DIR saves both themes at three widths.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const { seedKey } = require('./lib/seed-key.cjs');
const { pickLanguage } = require('./lib/lang-menu.cjs');
const root = path.resolve(__dirname, '..');
const source = require('./lib/dashboard-html.cjs').readDashboardHTML(root);
const now = new Date().toISOString();
const reset = h => new Date(Date.now() + h * 3600000).toISOString();
const base = { status: 'known', observed_at: now, operational: {} };
const image = { name: 'imagegen-primary', limit_name: 'GPT Image', window_minutes: 1440, used_percent: 0, reset_at: reset(16) };
const weekly = { name: 'primary', window_minutes: 10080, used_percent: 100, limit_reached: true, reset_at: reset(38) };
const accounts = [
  { ...base, account_key: 'codex-lock', account: 'codex@example.invalid', provider: 'codex', plan_type: 'pro_100', windows: [weekly, image] },
  { ...base, account_key: 'claude-lock', account: 'claude@example.invalid', provider: 'claude', windows: [
    { name: 'weekly', remaining_percent: 0, reset_at: reset(72) },
    { name: 'weekly-opus', remaining_percent: 25, reset_at: reset(48) },
    { name: '7d_sonnet', remaining_percent: 75, reset_at: reset(72) },
  ] },
  { ...base, account_key: 'open', account: 'codex-open@example.invalid', provider: 'codex', plan_type: 'pro_200', windows: [
    { ...weekly, used_percent: 20, limit_reached: false }, image,
    { name: 'code-review-primary', window_minutes: 10080, remaining_percent: 0, reset_at: reset(72) },
    { name: 'spark-primary', limit_name: 'Spark', window_minutes: 300 },
  ] },
  { ...base, account_key: 'only-lock', account: 'weekly-only@example.invalid', provider: 'codex', windows: [weekly] },
];

(async () => {
  const browser = await chromium.launch({ headless: true, executablePath: process.env.BROWSER_EXECUTABLE || undefined, args: ['--no-sandbox'] });
  const shots = process.env.SCREENSHOT_DIR;
  if (shots) fs.mkdirSync(shots, { recursive: true });
  try {
    for (const theme of ['light', 'dark']) for (const width of [412, 820, 1280]) {
      const page = await browser.newPage({ viewport: { width, height: 900 }, locale: 'ko-KR', colorScheme: theme, reducedMotion: 'reduce' });
      const errors = [];
      page.on('pageerror', e => errors.push(e.message));
      await seedKey(page);
      await page.route('**/*', async route => {
        const url = new URL(route.request().url());
        if (route.request().resourceType() === 'document') return route.fulfill({ contentType: 'text/html', body: source });
        if (url.pathname.endsWith('/data/accounts')) return route.fulfill({ json: { configured: true, snapshot_complete: true, accounts } });
        const asset = path.join(root, 'internal/dashboard/assets', path.basename(url.pathname));
        if (url.pathname.includes('/assets/') && fs.existsSync(asset)) return route.fulfill({ path: asset, contentType: 'font/woff2' });
        return route.fulfill({ status: 404 });
      });
      await page.goto('http://fixture.invalid/v0/resource/plugins/quota-monitor/dashboard');
      const card = key => page.locator(`[data-account-key="${key}"]`);
      const codex = card('codex-lock');
      const claude = card('claude-lock');
      await codex.waitFor();
      await page.evaluate(() => document.fonts.ready);
      assert.equal(await page.locator('html').getAttribute('data-theme'), theme === 'dark' ? 'dark' : null);
      for (const locked of [codex, claude]) {
        assert.equal(await locked.getAttribute('data-locked'), 'true');
        assert(await locked.locator('.quota-lock-note').isVisible());
        const layout = await locked.evaluate(el => {
          const section = el.querySelector('.quota-scoped');
          const row = section.querySelector('.quota-value-row');
          const lock = el.querySelector('.quota-lock-state');
          const rect = e => e.getBoundingClientRect();
          return {
            border: getComputedStyle(section).borderTopWidth,
            filter: getComputedStyle(section.parentElement).filter,
            align: rect(row).left - rect(lock.querySelector('.quota-lock-title')).left,
            gap: rect(section).top - rect(lock).bottom,
            top: rect(el).top,
            numberInRow: rect(row.querySelector('.quota-value-number')).right <= rect(row).right,
          };
        });
        assert.equal(layout.border, '1px');
        assert.equal(layout.filter, 'none');
        assert.equal(layout.align, 0);
        assert(layout.gap >= 8 && layout.top >= 88 && layout.numberInRow);
      }
      const imageRow = codex.locator('.quota-scoped [data-kind="imagegen-daily"]');
      assert.equal(await imageRow.locator('.quota-value-label').innerText(), 'GPT Image · 일간');
      assert.equal(await imageRow.locator('.quota-value-number').innerText(), '100%');
      assert.notEqual(await imageRow.locator('.quota-value-reset').innerText(), '—');
      assert.equal(await codex.locator('.quota-lock-weekly').count(), 0, 'weekly-only primary does not show a 5h quota');
      assert.equal(await card('only-lock').locator('.quota-scoped').count(), 0);
      assert.equal(await card('open').getAttribute('data-locked'), null, 'feature exhaustion does not lock the account');
      assert.equal(await card('open').locator('.prov-plan').innerText(), 'Pro 200');
      assert.equal(await page.locator('.quota-value-bar, progress, meter, [role="progressbar"], [role="meter"]').count(), 0);
      const value = row => row.locator('.quota-value-number').evaluate(el => [el.innerText, getComputedStyle(el).color]);
      const imageValue = await value(imageRow);
      assert.deepEqual(imageValue, await value(card('open').locator('[data-kind="imagegen-daily"]')));
      assert.deepEqual(await value(claude.locator('[data-kind="weekly-sonnet"]')), ['75%', imageValue[1]]);
      const opus = await value(claude.locator('[data-kind="weekly-opus"]'));
      assert.equal(opus[0], '25%');
      assert.notEqual(opus[1], imageValue[1]);
      assert.equal((await value(card('open').locator('[data-kind="code-review-weekly"]')))[0], '0%');
      assert.equal((await value(card('open').locator('[data-kind="scoped:spark-primary"]')))[0], '—');
      if (shots) await page.screenshot({ path: path.join(shots, `locked-quota-${width}-${theme}.png`), fullPage: true });
      await pickLanguage(page, '#languageToggle', 'en');
      assert.equal(await imageRow.locator('.quota-value-label').innerText(), 'GPT Image · Daily');
      assert.deepEqual(errors, []);
      await page.close();
    }
    console.log('PASS scoped quotas: Codex and Claude, light/dark @412/820/1280');
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; });
