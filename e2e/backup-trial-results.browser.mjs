import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import path from 'node:path';
import { readFile } from 'node:fs/promises';
import { chromium, expect as playwrightExpect } from '@playwright/test';

const expect = playwrightExpect.configure({ timeout: 30_000 });

const root = path.resolve(import.meta.dirname, '../frontend');
process.chdir(root);
const { createServer } = createRequire(path.join(root, 'package.json'))('vite');
const server = await createServer({ root, configFile: false, server: { host: '127.0.0.1', port: 0 } });
const reportFor = (instances, checks = []) => ({
  backup_id: result.backup_id, restore_run_id: result.restore_run_id,
  generated_at: '2026-12-18T02:00:00Z', checks, teams: [31], verified_manifest_counts: { users: 5, skills: 2 },
  instances: instances.map(item => ({
    instance_id: item.instance_id, runtime: item.runtime, mode: item.mode,
    current_status: 'stopped', has_workspace: !!item.workspace_path || !!item.site_workspace,
    site_workspace: !!item.site_workspace, indexed_sessions: item.sessions?.length,
  })),
});
const result = {
  backup_id: 'a'.repeat(32),
  restore_run_id: 'b'.repeat(64),
  instances: [{
    instance_id: 7405, name: `OpenCode ${'恢复项目'.repeat(36)}`, runtime: 'opencode', mode: 'lite',
    workspace_path: 'home/workspace/project', workspace_entries: 50,
    sessions: [
      { id: 'ses_parent', title: 'Source parent', native_path: '/dGVzdA/session/ses_parent' },
      { id: 'ses_child', title: 'Source child', parent_id: 'ses_parent', native_path: '/dGVzdA/session/ses_child', project_path: '/target/project/nested' },
    ],
  }, {
    instance_id: 7404, name: 'OpenClaw', runtime: 'openclaw', mode: 'pro',
    sessions: [
      { id: 'main:restored-1', title: 'Main conversation', agent: 'main' },
      { id: 'work:restored-2', title: 'Work conversation', agent: 'work' },
    ],
  }, {
    instance_id: 7408, name: 'DeepSeek Harness', runtime: 'deepseek-harness', mode: 'pro',
    sessions: [{ id: 'dsh-1', title: 'Restored history', project_path: '/config/workspace/project' }],
  }],
};

let browser;
try {
  await server.listen();
  const origin = `http://127.0.0.1:${server.httpServer.address().port}`;
  const executablePath = process.env.CM_BROWSER_EXECUTABLE;
  browser = await chromium.launch(executablePath ? { executablePath } : { channel: 'chrome' });
  for (const [locale, width] of [['zh-CN', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const page = await browser.newPage({ viewport: { width, height: 900 }, reducedMotion: 'reduce' });
    await page.addInitScript((language) => {
      localStorage.setItem('clawmanager_locale', language);
      localStorage.setItem('access_token', 'test-restored-account');
    }, locale);
    await page.route('**/api/v1/auth/me', (route) => route.fulfill({ json: { data: { id: 1, username: 'admin', role: 'admin' } } }));
    await page.route('**/api/v1/instances/*/status', (route) => route.fulfill({ json: { data: { instance_status: { status: 'running', availability: 'available' } } } }));
    await page.route('**/api/v1/trial-runtime/result', async (route) => {
      await new Promise((resolve) => setTimeout(resolve, 160));
      await route.fulfill({ json: { ...result, team: { team_id: 31, name: 'Restored team fixture' }, teams: [],
        checks: [], ai_gateway: true, skill_hub: true, resources: true } });
    });
    await page.goto(origin + '/restore-results', { waitUntil: 'domcontentloaded', timeout: 75_000 });
    const resources = page.getByRole('region', { name: /^(已恢复的资源|Restored resources)$/ });
    await expect(resources.getByText('Restored team fixture')).toBeVisible();
    await expect(resources.getByRole('link')).toHaveCount(0);
    await expect(page.getByText(/隔离运行入口已启用|Isolated runtime access enabled/)).toHaveCount(0);
    await expect(page.getByRole('checkbox')).toHaveCount(0);
    await expect(page.getByText(/实例已就绪|Instance ready/, { exact: true })).toHaveCount(3);
    await expect(page.getByText(/^(待核对|Pending|已核对|Verified|逐项验收|Review items)$/)).toHaveCount(0);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'overview-' + locale + '-' + width + '.png') });
    if (locale === 'zh-CN') {
      const check = { instance_id: 7405, item: 'history' };
      await page.route('**/api/v1/trial-runtime/report?*', route => route.fulfill({ json: reportFor(result.instances, [check, check]) }));
      const pending = page.waitForEvent('download');
      await page.getByRole('button', { name: '下载验收报告' }).click();
      const file = await pending;
      assert.equal(file.suggestedFilename(), '恢复验收报告-2026-12-18.html');
      const html = await readFile(await file.path(), 'utf8');
      assert.doesNotMatch(html, /restore_run_id|workspace_path|target\/project|ses_child|reviewer_id|verified_manifest_counts/);
      const report = await browser.newPage({ viewport: { width: 1280, height: 900 } });
      await report.setContent(html);
      assert.doesNotMatch(html, /待核对|已核对|核对记录/);
      await expect(report.getByText(/独立实例 3/)).toBeVisible();
      await expect(report.getByText('2 场', { exact: true })).toHaveCount(2);
      await expect(report.getByText('已停止')).toHaveCount(3);
      const name = report.locator('tbody tr').first().locator('span');
      assert.ok(await name.evaluate(node => node.scrollWidth > node.clientWidth && node.title === node.textContent));
      await name.focus();
      assert.ok(await name.evaluate(node => node.scrollWidth === node.clientWidth));
      await name.blur();
      await expect(report.getByText(/Restored team fixture/)).toBeVisible();
      if (process.env.CM_TRIAL_SCREENSHOTS) await report.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'report.png') });
      await report.close();
    }
    await expect(resources.getByText(/^(AI 网关|AI Gateway)$/)).toBeVisible();
    await expect(resources.getByText('Skill Hub', { exact: true })).toBeVisible();
    await expect(resources.getByText(/^(平台设置|Platform settings)$/)).toBeVisible();
    const instances = page.getByRole('region', { name: /^(已恢复的实例|Restored instances)$/ });
    await expect(instances.getByText('3', { exact: true })).toBeVisible();
    await expect(instances.locator('li :is(a, button, input)')).toHaveCount(0);
    await page.close();
  }
  {
    const page = await browser.newPage({ viewport: { width: 390, height: 900 } });
    await page.addInitScript(() => {
      localStorage.setItem('clawmanager_locale', 'en');
      localStorage.setItem('access_token', 'test-restored-account');
    });
    const writes = [];
    page.on('request', request => {
      if (/\/api\/v1\/(trial-runtime|instances)\//.test(request.url()) && request.method() !== 'GET') writes.push(request.url());
    });
    await page.route('**/api/v1/trial-runtime/report?*', route => route.fulfill({ json: reportFor(result.instances.slice(0, 1)) }));
    let instanceStatus = { status: 'stopped', availability: 'unavailable' };
    await page.route('**/api/v1/auth/me', (route) => route.fulfill({ json: { data: { id: 1, username: 'admin', role: 'admin' } } }));
    await page.route('**/api/v1/trial-runtime/result', (route) => route.fulfill({ json: { ...result, checks: [{ instance_id: 7405, item: 'history' }], instances: result.instances.slice(0, 1) } }));
    await page.route('**/api/v1/instances/7405/status', (route) => route.fulfill({ json: { data: { instance_status: instanceStatus } } }));
    await page.goto(origin + '/restore-results?review=1');
    await expect(page.getByText('Stopped', { exact: true })).toBeVisible();
    const results = page.getByRole('region', { name: 'Restore results', exact: true });
    await expect(results.locator('a, input:visible')).toHaveCount(0);
    await expect(results.getByRole('button', { name: 'Start instance' })).toHaveCount(0);
    await expect(results.getByRole('button', { name: 'Search restored instances' })).toBeVisible();
    await expect(results.getByText(/Review items|Verified|Pending/)).toHaveCount(0);
    instanceStatus = { status: 'creating', availability: 'starting' };
    await expect(page.getByText('Starting', { exact: true })).toBeVisible({ timeout: 12_000 });
    instanceStatus = { status: 'running', availability: 'available' };
    await expect(page.getByText('Instance ready', { exact: true })).toBeVisible({ timeout: 12_000 });
    const download = page.waitForEvent('download');
    await page.getByRole('button', { name: 'Download acceptance report' }).click();
    const file = await download;
    assert.match(file.suggestedFilename(), /^restore-.*html$/);
    const html = await readFile(await file.path(), 'utf8');
    assert.match(html, /Instance details/);
    assert.doesNotMatch(html, /Pending checks|Verified|Review items/);
    assert.deepEqual(writes, []);
    await page.close();
  }
  {
    const page = await browser.newPage();
    await page.addInitScript(() => {
      localStorage.setItem('clawmanager_locale', 'en');
      localStorage.setItem('access_token', 'test-restored-account');
    });
    await page.context().route('**/api/v1/auth/me', (route) => route.fulfill({ json: { data: { id: 1, username: 'admin', role: 'admin' } } }));
    await page.context().route('**/api/v1/trial-runtime/result', (route) => route.fulfill({ json: result }));
    await page.context().route('**/api/v1/instances/*/status', (route) => route.fulfill({ json: { data: { instance_status: { status: 'stopped' } } } }));
    await page.context().route('**/api/v1/instances/7408', (route) => route.fulfill({ json: { data: { instance: {
      id: 7408, user_id: 1, name: 'DeepSeek Harness', type: 'deepseek-harness', runtime_type: 'desktop',
      instance_mode: 'pro', status: 'stopped', cpu_cores: 1, memory_gb: 2, disk_gb: 10,
    } } } }));
    await page.context().route('**/api/v1/instances?*', (route) => route.fulfill({ json: { data: { instances: [], total: 0, page: 1, page_size: 20 } } }));
    await page.goto(origin + '/instances/7408?restoredSession=dsh-1');
    await expect(page.getByRole('complementary', { name: 'Restored session location' }).getByText('/config/workspace/project', { exact: true })).toBeVisible();
    await page.close();
  }
  {
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    await page.addInitScript(() => {
      localStorage.setItem('clawmanager_locale', 'zh');
      localStorage.setItem('access_token', 'test-restored-account');
    });
    const instances = Array.from({ length: 4200 }, (_, i) => ({
      name: i === 0 ? '<script>example</script>' : 'Lite fixture ' + (i + 1),
      instance_id: 20001 + i, mode: 'lite', runtime: 'hermes', site_workspace: true,
    }));
    await page.route('**/api/v1/auth/me', route => route.fulfill({ json: { data: { id: 7, username: 'example', role: 'user' } } }));
    await page.route('**/api/v1/trial-runtime/result', route => route.fulfill({ json: { ...result, checks: [], instances, team: { team_id: 31, name: 'Unified backup demo' }, ai_gateway: true, skill_hub: true, resources: true } }));
    await page.route('**/api/v1/instances/*/status', route => route.fulfill({ json: { data: { instance_status: { status: 'stopped' } } } }));
    await page.route('**/api/v1/trial-runtime/report?*', route => route.fulfill({
      json: { ...reportFor(instances), teams: [], verified_manifest_counts: undefined },
    }));
    await page.goto(origin + '/restore-results');
    const section = page.getByRole('region', { name: '已恢复的实例' });
    const cards = section.getByRole('listitem');
    const number = section.getByRole('spinbutton', { name: '页码' });
    const next = section.getByRole('button', { name: '下一页' });
    const previous = section.getByRole('button', { name: '上一页' });
    const jump = section.getByRole('button', { name: '跳转' });
    async function checkGrid(width, height) {
      await page.setViewportSize({ width, height });
      await expect(next).toBeVisible();
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
      await expect.poll(() => cards.evaluateAll(items => {
        if (!items.length) return false;
        const first = items[0].getBoundingClientRect();
        const columns = items.filter(item => item.getBoundingClientRect().top === first.top).length;
        const list = items[0].parentElement;
        const gap = parseFloat(getComputedStyle(list).rowGap);
        const remaining = list.getBoundingClientRect().bottom - items.at(-1).getBoundingClientRect().bottom;
        return items.length % columns === 0 && remaining >= -1 && remaining < first.height + gap;
      })).toBe(true);
      const count = await cards.count();
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      await expect(next).toBeInViewport({ ratio: 1 });
      await expect(number).toHaveAttribute('max', String(Math.ceil(4200 / count)));
      console.log('Grid', width, height, count);
      if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'grid-' + width + '.png') });
      return count;
    }
    const mobile = await checkGrid(390, 844);
    await expect(previous).toBeDisabled();
    await next.click();
    await expect(number).toHaveValue('2');
    await expect(page.getByText('逐项验收')).toHaveCount(0);
    await page.reload();
    await expect(cards.first()).toContainText('Lite fixture ' + (mobile + 1));
    await expect(page.getByRole('button', { name: '启动实例' })).toHaveCount(0);
    await previous.click();
    await checkGrid(320, 640);
    await checkGrid(768, 800);
    const short = await checkGrid(1280, 660);
    const tall = await checkGrid(1280, 1024);
    assert.ok(tall > short);
    const desktop = await checkGrid(1440, 900);
    assert.ok(desktop > mobile);
    const wide = await checkGrid(1920, 920);
    assert.ok(wide > desktop);
    const last = Math.ceil(4200 / wide);
    await number.fill(String(last + 1));
    await jump.click();
    assert.equal(await number.evaluate(el => el.validity.rangeOverflow), true);
    await expect(previous).toBeDisabled();
    await number.fill(String(last));
    await number.press('Enter');
    await expect(next).toBeDisabled();
    await expect(cards.last()).toContainText('Lite fixture 4200');
    await number.fill('3');
    await jump.click();
    await expect(cards.first()).toContainText('Lite fixture ' + (wide * 2 + 1));
    const openSearch = section.getByRole('button', { name: '搜索已恢复的实例' });
    await openSearch.click();
    const search = section.getByRole('textbox', { name: '搜索已恢复的实例' });
    await expect(search).toBeFocused();
    await search.fill('LITE fiXture 41');
    await expect(cards.first()).toContainText('Lite fixture 41');
    await expect(number).toHaveValue('1');
    await expect(section.getByText('111 / 4,200')).toBeVisible();
    await next.click();
    await page.reload();
    await expect(search).toHaveValue('LITE fiXture 41');
    await expect(number).toHaveValue('2');
    await search.fill('no-such-instance');
    await expect(section.getByText('没有匹配的实例。')).toBeVisible();
    await expect(cards).toHaveCount(0);
    await expect(number).toHaveCount(0);
    await search.fill('');
    await search.press('Escape');
    await expect(openSearch).toBeFocused();
    await page.setViewportSize({ width: 390, height: 844 });
    await openSearch.click();
    await expect(cards.first()).toContainText('#20001');
    await search.fill('#24200');
    await expect(cards).toHaveCount(1);
    await expect(cards.first()).toContainText('Lite fixture 4200');
    await search.fill('20001');
    await expect(cards).toHaveCount(1);
    await expect(cards.first()).toContainText('#20001');
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'search.png') });
    const pending = page.waitForEvent('download');
    await page.getByRole('button', { name: '下载验收报告' }).click();
    const html = await readFile(await (await pending).path(), 'utf8');
    assert.match(html, /独立实例 4,200/);
    assert.match(html, /随整站恢复/);
    assert.doesNotMatch(html, /待核对|已核对/);
    assert.match(html, /Lite fixture 4200/);
    assert.equal((html.match(/<tbody>[\s\S]*?<\/tbody>/)?.[0].match(/<tr>/g) ?? []).length, 4200);
    assert.match(html, /当前账号/);
    assert.match(html, /&lt;script&gt;example/);
    assert.doesNotMatch(html, /<script>|所有账号|verified_manifest_counts/);
    await page.close();
  }
  for (const [status, data, text] of [[503, {}, 'Could not load the restore results.'], [200, { ...result, instances: [] }, 'There are no restore results available to this account.']]) {
    const page = await browser.newPage();
    await page.addInitScript(() => {
      localStorage.setItem('clawmanager_locale', 'en');
      localStorage.setItem('access_token', 'test-restored-account');
    });
    await page.route('**/api/v1/auth/me', (route) => route.fulfill({ json: { data: { id: 1, username: 'admin', role: 'admin' } } }));
    await page.route('**/api/v1/trial-runtime/result', (route) => route.fulfill({ status, json: data }));
    await page.goto(origin + '/restore-results', { waitUntil: 'domcontentloaded', timeout: 75_000 });
    await expect(page.getByText(text)).toBeVisible();
    if (status === 503) await expect(page.getByRole('button', { name: 'Retry' })).toBeEnabled();
    await page.close();
  }
  console.log('Restore results passed read-only layouts, legacy URLs, status polling, offline reports, 4200 instances, adaptive grid, page jumps, search, empty and failure checks');
} finally {
  try { await browser?.close(); } finally { await server.close(); }
}
