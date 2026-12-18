import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import path from 'node:path';
import { chromium, expect as playwrightExpect } from '@playwright/test';

const expect = playwrightExpect.configure({ timeout: 30_000 });

const root = path.resolve(import.meta.dirname, '../frontend');
process.chdir(root);
const { createServer } = createRequire(path.join(root, 'package.json'))('vite');
const server = await createServer({ root, configFile: false, server: { host: '127.0.0.1', port: 0 } });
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
        ai_gateway: true, skill_hub: true, resources: true } });
    });
    await page.goto(origin + '/restore-results', { waitUntil: 'domcontentloaded', timeout: 75_000 });
    const resources = page.getByRole('region', { name: /^(已恢复的资源|Restored resources)$/ });
    await expect(resources.getByRole('link', { name: /Restored team fixture/ })).toHaveAttribute('href', '/teams/31');
    await expect(resources.getByRole('link', { name: /^(AI 网关|AI Gateway)$/ })).toHaveAttribute('href', '/admin/ai-gateway');
    await expect(resources.getByRole('link', { name: 'Skill Hub', exact: true })).toHaveAttribute('href', '/skill-hub');
    await expect(resources.getByRole('link', { name: /^(平台设置|Platform settings)$/ })).toHaveAttribute('href', '/admin/settings');
    const instances = page.getByRole('region', { name: /^(已恢复的实例|Restored instances)$/ });
    await expect(instances.getByText('3', { exact: true })).toBeVisible();
    const disclosure = page.getByText(/2 场恢复会话|2 restored sessions/, { exact: true }).first();
    await expect(disclosure).toBeVisible();
    await disclosure.focus();
    await page.keyboard.press('Enter');
    await expect(page.getByRole('link', { name: 'Source child' })).toHaveAttribute('href', '/instances/7405?restoredSession=ses_child');
    await expect(page.getByRole('link', { name: /打开工作区|Open workspace/ })).toHaveAttribute('href', '/instances/7405?restoredWorkspace=1');
    await expect(page.getByText('/target/project/nested', { exact: true })).toBeVisible();
    await expect(page.getByText(/实例已就绪|Instance ready/, { exact: true })).toHaveCount(3);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow at ${locale}/${width}`);
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `restore-results-${locale}-${width}.png`) });
    await page.close();
  }
  {
    const page = await browser.newPage({ viewport: { width: 390, height: 900 } });
    await page.addInitScript(() => {
      localStorage.setItem('clawmanager_locale', 'en');
      localStorage.setItem('access_token', 'test-restored-account');
    });
    let runID = result.restore_run_id;
    let instanceStatus = { status: 'stopped', availability: 'unavailable' };
    let starts = 0;
    await page.route('**/api/v1/auth/me', (route) => route.fulfill({ json: { data: { id: 1, username: 'admin', role: 'admin' } } }));
    await page.route('**/api/v1/trial-runtime/result', (route) => route.fulfill({ json: { ...result, restore_run_id: runID, instances: result.instances.slice(0, 1) } }));
    await page.route('**/api/v1/instances/7405/status', (route) => route.fulfill({ json: { data: { instance_status: instanceStatus } } }));
    await page.route('**/api/v1/instances/7405/start', (route) => {
      assert.equal(route.request().method(), 'POST');
      starts += 1;
      if (starts === 1) return route.fulfill({ status: 409, json: { error: 'Runtime pool is not ready.' } });
      instanceStatus = { status: 'creating', availability: 'starting' };
      return route.fulfill({ json: { success: true } });
    });
    await page.goto(origin + '/restore-results');
    const history = page.getByRole('checkbox', { name: 'History verified' });
    const workspace = page.getByRole('checkbox', { name: 'Workspace verified' });
    const start = page.getByRole('button', { name: 'Start instance' });
    await expect(history).toBeDisabled();
    await start.click();
    await expect(page.getByText('Runtime pool is not ready.', { exact: true })).toBeVisible();
    await start.click();
    await expect(page.getByText('Starting', { exact: true })).toBeVisible();
    await expect(start).toBeDisabled();
    instanceStatus = { status: 'running', availability: 'available' };
    await expect(page.getByText('Instance ready', { exact: true })).toBeVisible({ timeout: 12_000 });
    assert.equal(starts, 2);
    await history.check();
    await workspace.check();
    await page.reload();
    await expect(history).toBeChecked();
    await expect(workspace).toBeChecked();
    runID = 'c'.repeat(64);
    await page.reload();
    await expect(history).not.toBeChecked();
    await expect(workspace).not.toBeChecked();
    await page.close();
  }
  {
    const page = await browser.newPage();
    await page.addInitScript(() => {
      localStorage.setItem('clawmanager_locale', 'en');
      localStorage.setItem('access_token', 'test-restored-account');
    });
    await page.route('**/api/v1/auth/me', (route) => route.fulfill({ json: { data: { id: 1, username: 'admin', role: 'admin' } } }));
    await page.route('**/api/v1/trial-runtime/result', (route) => route.fulfill({ json: result }));
    await page.route('**/api/v1/instances/*/status', (route) => route.fulfill({ json: { data: { instance_status: { status: 'stopped' } } } }));
    await page.route('**/api/v1/instances/7408', (route) => route.fulfill({ json: { data: { instance: {
      id: 7408, user_id: 1, name: 'DeepSeek Harness', type: 'deepseek-harness', runtime_type: 'desktop',
      instance_mode: 'pro', status: 'stopped', cpu_cores: 1, memory_gb: 2, disk_gb: 10,
    } } } }));
    await page.route('**/api/v1/instances?*', (route) => route.fulfill({ json: { data: { instances: [], total: 0, page: 1, page_size: 20 } } }));
    await page.goto(origin + '/restore-results');
    await page.getByText('2 restored sessions', { exact: true }).nth(1).click();
    await expect(page.getByText('Agent main', { exact: true })).toBeVisible();
    await expect(page.getByText('Agent work', { exact: true })).toBeVisible();
    await page.getByText('1 restored session', { exact: true }).click();
    await page.getByRole('link', { name: 'Restored history', exact: true }).click();
    await expect(page).toHaveURL(/\/instances\/7408\?restoredSession=dsh-1$/);
    await expect(page.getByRole('complementary', { name: 'Restored session location' }).getByText('/config/workspace/project', { exact: true })).toBeVisible();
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
  console.log('Restore results passed layouts, status and startup, session navigation, verification, empty and failure checks');
} finally {
  try { await browser?.close(); } finally { await server.close(); }
}
