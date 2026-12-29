import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import path from 'node:path';
import { chromium, expect } from '@playwright/test';

const root = path.resolve(import.meta.dirname, '../frontend');
const { createServer } = createRequire(path.join(root, 'package.json'))('vite');
process.chdir(root);
const fixture = '/trial-selection-fixture';
const moduleID = '\0trial-selection-fixture';
const server = await createServer({
  root,
  server: { host: '127.0.0.1', port: 0 },
  plugins: [{
    name: 'trial-selection-fixture',
    resolveId(id) { if (id === `${fixture}.js`) return moduleID; },
    load(id) {
      if (id !== moduleID) return;
      return `
        import React from 'react';
        import { createRoot } from 'react-dom/client';
        import { FluentProvider, webLightTheme } from '@fluentui/react-components';
        import { I18nProvider } from '/src/contexts/I18nContext.tsx';
        import TrialBackupPanel from '/src/pages/admin/backups/TrialBackupPanel.tsx';
        import '/src/index.css';
        import '/src/styles/design-tokens.css';
        import '/src/styles/management-ui.css';
        const { QueryClientProvider, QueryClient } = await import('@tanstack/react-query');
        let content = React.createElement(TrialBackupPanel);
        if (location.search === '?dashboard') {
          const { default: AdminDashboard } = await import('/src/pages/admin/AdminDashboard.tsx');
          const { AuthProvider } = await import('/src/contexts/AuthContext.tsx');
          const { BrowserRouter } = await import('react-router-dom');
          content = React.createElement(BrowserRouter, null,
            React.createElement(AuthProvider, null, React.createElement(AdminDashboard)));
        }
        createRoot(document.getElementById('root')).render(
          React.createElement(FluentProvider, { theme: webLightTheme },
            React.createElement(I18nProvider, null, React.createElement(QueryClientProvider, { client: new QueryClient() }, content))));`;
    },
    configureServer(vite) {
      vite.middlewares.use(async (req, res, next) => {
        if (req.url?.split('?')[0] !== fixture) return next();
        res.setHeader('Content-Type', 'text/html');
        res.end(await vite.transformIndexHtml(fixture, `<!DOCTYPE html><meta name="viewport" content="width=device-width, initial-scale=1"><div id="root"></div><script type="module" src="${fixture}.js"></script>`));
      });
    },
  }],
});

const source = { user_id: 7, instance_id: 42 };
const scopeNames = {
  en: ['All available content', 'Choose backup contents'],
  zh: ['全部可备份内容', '自选备份内容'],
  ja: ['バックアップ可能なすべての内容', '内容を選択'],
  ko: ['백업 가능한 모든 콘텐츠', '백업 내용 선택'],
  de: ['Alle sicherbaren Inhalte', 'Inhalte auswählen'],
};
const sessions = (count, start = 1) => Array.from({ length: count }, (_, index) => ({
  id: `session-${String(index + start).padStart(3, '0')}`,
  title: `Conversation ${index + start} ${'长いセッション名'.repeat(12)}`,
}));

let browser;
try {
  await server.listen();
  const origin = `http://127.0.0.1:${server.httpServer.address().port}`;
  const executablePath = process.env.CM_BROWSER_EXECUTABLE;
  browser = await chromium.launch(executablePath ? { executablePath } : { channel: 'chrome' });

  for (const [locale, width, name] of [['zh', 1440, '查看备份'], ['en', 1280, 'View backups'], ['ja', 768, 'バックアップを表示'], ['ko', 390, '백업 보기'], ['de', 320, 'Backups anzeigen']]) {
    const page = await browser.newPage({ viewport: { width, height: 900 }, reducedMotion: 'reduce' });
    await page.addInitScript(value => {
      localStorage.setItem('clawmanager_locale', value);
      localStorage.setItem('access_token', 'fixture');
    }, locale);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    const metric = { used: 1, capacity: 4, requested: 1, allocatable: 4 };
    let state = 'low';
    await page.route('**/api/v1/**', async route => {
      switch (new URL(route.request().url()).pathname.split('/').at(-1)) {
        case 'me': return route.fulfill({ json: { data: { id: 7, username: 'admin', role: 'admin' } } });
        case 'dashboard': return route.fulfill({ json: { data: {
          window: { start: '2026-12-16', end: '2026-12-23' }, timezone: 'UTC+8',
          usage: { currencies: [], total_tokens: 0, conversations: 0 }, history: [], models: [], coverage: {}, types: [],
          total_users: 10, active_users: 3, total_instances: 0, active_instances: 0,
        } } });
        case 'cluster-resources': return route.fulfill({ json: { data: {
          cpu: metric, memory: metric, disk: metric, nodes: [], ready_nodes: 0, node_count: 0,
        } } });
        case 'alerts':
          if (state === 'unavailable') return route.fulfill({ status: 503, json: {} });
          if (state === 'disabled') return route.fulfill({ status: 204 });
          if (state === 'restore') return route.fulfill({ json: { restore_issue: 'reset_unknown' } });
          if (state === 'pending') return route.fulfill({ json: { pending: true, archive_issues: 2 } });
          if (state === 'healthy') return route.fulfill({ json: { failed: false, skipped: false } });
          return route.fulfill({ json: { failed: true, skipped: true, offsite_issues: 2, freshness: 'overdue', storage: 'low', used_pct: 92, warning_pct: 80 } });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture + '?dashboard', { waitUntil: 'domcontentloaded', timeout: 90000 });
    const open = page.getByRole('link', { name, exact: true });
    await expect(open).toBeVisible({ timeout: 30000 });
    await expect(open).toHaveAttribute('href', '/admin/backups/records');
    const alert = open.locator('..');
    await expect(alert).toContainText('92%');
    await expect(alert).toContainText('80%');
    const refresh = async value => {
      state = value;
      const next = page.waitForResponse(response => response.url().endsWith('/trial/alerts'));
      await page.evaluate(() => { window.dispatchEvent(new Event('offline')); window.dispatchEvent(new Event('online')); });
      await next;
    };
    if (locale === 'zh') {
      await expect(alert).toContainText('异地副本未通过校验 (2)');
      await expect(alert).toContainText('最近一次备份失败');
      await expect(alert).toContainText('近 7 天没有成功备份');
      await expect(alert).toContainText('上次定时备份未执行');
      await refresh('unavailable');
      await expect(alert).toContainText('无法更新备份提醒');
      await expect(alert).toContainText('92%');
      await refresh('healthy');
      await expect(open).toHaveCount(0);
      await refresh('low');
      await expect(open).toBeVisible();
      await refresh('pending');
      await expect(alert).toContainText('最近一次备份状态待确认');
      await expect(alert).toContainText('有异常归档');
      await expect(alert).not.toContainText('最近一次备份失败');
      await refresh('restore');
      const targetLink = page.getByRole('link', { name: '查看恢复记录', exact: true });
      await expect(targetLink).toHaveAttribute('href', '/admin/backups/records');
      await expect(targetLink.locator('..')).toContainText('上次清空恢复数据的结果待确认');
      await refresh('disabled');
      await expect(targetLink).toHaveCount(0);
      await expect(open).toHaveCount(0);
      await refresh('low');
      await expect(open).toBeVisible();
    }
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'alerts-' + width + '.png'), fullPage: true });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth && document.querySelector('main').scrollWidth <= document.querySelector('main').clientWidth), 'alerts overflow at ' + width);
    await open.press('Enter');
    await expect(page).toHaveURL(origin + '/admin/backups/records');
    assert.deepEqual(errors, []);
    await page.close();
  }
  console.log('Admin backup alerts, recovery, disconnected data, inactive sites and locale layouts passed');

  const emptyImports = { items: [], total: 0, matched: 0, page: 1, verified: 0, issues: 0, bytes: 0, can_delete: false };
  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 390], ['zh', 390]]) {
    const zh = locale === 'zh';
    const page = await browser.newPage({ viewport: { width, height: 960 }, reducedMotion: 'reduce' });
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    let state = zh ? 'error' : 'normal';
    const calls = [];
    const id = 'a'.repeat(32);
    let progress = 'pending';
    let probes = 0;
    let lostCheck = false;
    await page.route('**/api/v1/trial-runtime/archive-ready', route => {
      const headers = route.request().headers();
      assert.equal(headers['x-trial-resume-job'], 'apply');
      assert.equal(headers['x-trial-resume-run'], '0'.repeat(64));
      assert.equal(headers.authorization, undefined);
      probes++;
      if (probes === 1 && zh) return route.abort();
      return route.fulfill({ status: 204, headers: { 'X-Trial-Resume-Job': probes === 1 ? 'stale' : 'apply' } });
    });
    let cleanupState = 'unregistered';
    const items = Array.from({ length: 6 }, (_, i) => ({
      cleanup_token: i === 3 ? 'f'.repeat(64) : undefined,
      cleanup_hold: i === 0 ? 'reserved' : i === 2 ? 'pending' : i !== 3 ? 'missing' : undefined,
      revision: i === 1 ? 'archive-' + 'x'.repeat(55) : 'archive-' + i,
      backup_id: id, restore_run_id: String(i).repeat(64), archived_ms: 1798765200000 - 86400000 * i,
      stats_pending: i === 2, workspace_bytes: i === 2 ? 0 : 51257344, skills_bytes: i === 2 ? 0 : 51056640, database_bytes: i === 2 ? 0 : 8896512,
      ciphertext_sha256: i === 0 || i === 3 ? 'b'.repeat(64) : undefined,
    }));
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const request = route.request();
      const endpoint = new URL(request.url()).pathname.split('/').at(-1);
      if (request.method() !== 'GET') calls.push(endpoint);
      switch (endpoint) {
        case 'readiness': return route.fulfill({ json: { archive_history: true, missing: ['trial_environment_source'], restore_missing: [], import_available: true,
          environment: { state: 'prepared', profile: { side: 'target', revision: 'fixture',
            source: { cluster: 'source', namespace: 'cm-drill-source', artifact_claim: 'backup-export' },
            target: { cluster: 'target', namespace: 'cm-drill-target', artifact_claim: 'backup-import' } } } } });
        case 'task': return route.fulfill({ json: { task: null } });
        case 'imports': return route.fulfill({ json: emptyImports });
        case 'archives':
          if (state === 'error') return route.fulfill({ status: 503, json: {} });
          if (state === 'empty') return route.fulfill({ json: { items: [], captured_ms: 1798765200000 } });
          await new Promise(resolve => setTimeout(resolve, 300));
          return route.fulfill({ json: { items, resume_run: items[0].restore_run_id, captured_ms: 1798765200000, revision: 'fixture',
            cleanup: { state: cleanupState, job_uid: 'cleanup-once', restore_run_id: items[3].restore_run_id } } });
        case 'cleanup':
          assert.equal(request.method(), 'POST');
          assert.ok(request.url().endsWith('/archives/' + items[3].restore_run_id + '/cleanup'));
          assert.deepEqual(request.postDataJSON(), { confirm_deletion: true, job_uid: 'cleanup-once', token: 'f'.repeat(64) });
          cleanupState = 'running';
          delete items[3].cleanup_token;
          items[3].cleanup_hold = 'submitted';
          return route.abort();
        case 'check':
        case 'resume': {
          assert.ok(request.url().includes('/archives/' + items[0].restore_run_id + '/'));
          if (request.method() === 'POST') {
            assert.deepEqual(request.postDataJSON(), { check_uid: 'check', apply_uid: 'apply', confirm: endpoint === 'resume' });
            progress = endpoint === 'check' ? 'checking' : 'switching';
            if (endpoint === 'resume' && zh) return route.abort();
          }
          if (locale === 'ja' && request.method() === 'GET' && progress === 'checking' && !lostCheck) {
            lostCheck = true;
            return route.abort();
          }
          const result = { state: progress, stage: 'package', check_uid: 'check', apply_uid: 'apply', restore_run_id: items[0].restore_run_id };
          if (request.method() === 'GET' && progress === 'checking') progress = locale === 'de' ? 'check_failed' : 'ready';
          return route.fulfill({ json: result });
        }
        case 'preflight':
          assert.ok(request.url().endsWith(id + '/preflight'));
          return route.fulfill({ json: { backup_id: id, ciphertext_sha256: 'd'.repeat(64), readback_verified: true } });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture);
    const summary = page.locator('summary').filter({ hasText: zh ? '环境归档' : 'Archived environments' });
    const panel = summary.locator('..');
    await summary.press('Enter');
    if (zh) {
      await expect(panel.getByRole('alert')).toBeVisible();
      state = 'empty';
      await panel.getByRole('button', { name: '重试' }).click();
      await expect(panel).toContainText('暂无环境归档');
      await summary.press('Enter');
      await expect(panel).not.toHaveAttribute('open', '');
      await expect(panel.getByText('暂无环境归档。')).toHaveCount(0);
      state = 'normal';
      await summary.press('Enter');
    }
    await expect(panel.getByRole('status')).toBeVisible();
    await expect(panel.locator('li')).toHaveCount(5);
    await expect(panel).toContainText('48.9 MiB');
    await expect(panel.getByRole('button', { name: zh ? '恢复备份时的数据（先预检）' : 'Restore backup data (check first)' })).toHaveCount(2);
    await expect(panel.locator('li').nth(2)).toContainText(zh ? '用量待统计' : 'Usage pending');
    await expect(panel.locator('li').nth(2)).not.toContainText('0 B');
    const preview = panel.getByRole('button', { name: zh ? '预览归档清理' : 'Preview archive cleanup' });
    await preview.press('Enter');
    await expect(panel).toContainText(zh ? '可复核 1 个' : '1 for review');
    await expect(panel.locator('li').first()).toContainText(zh ? '保留 · 已登记切换任务' : 'Keep · Registered for switching');
    await expect(panel.locator('li').nth(3)).toContainText(zh ? '可复核' : 'For review');
    assert.deepEqual(calls, []);
    assert.ok(await panel.evaluate(el => el.scrollWidth <= el.clientWidth && document.documentElement.scrollWidth <= window.innerWidth));
    if (process.env.CM_TRIAL_SCREENSHOTS) await panel.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'archives-' + locale + '-' + width + '.png') });
    const downloadRequest = panel.getByRole('button', { name: zh ? '下载清理登记信息' : 'Download cleanup request' });
    const cleanup = panel.getByRole('button', { name: zh ? '清理此归档' : 'Clean up this archive', exact: true });
    await expect(cleanup).toHaveCount(0);
    const [file] = await Promise.all([page.waitForEvent('download'), downloadRequest.press('Enter')]);
    const chunks = [];
    for await (const chunk of await file.createReadStream()) chunks.push(chunk);
    const registration = JSON.parse(Buffer.concat(chunks).toString());
    assert.equal(registration.archive_revision, 'archive-3');
    assert.equal(registration.restore_run_id, items[3].restore_run_id);
    assert.equal(registration.revision, 'fixture');
    assert.equal(registration.cleanup_token, undefined);
    cleanupState = 'ready';
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    await expect(cleanup).toBeVisible();
    await cleanup.press('Enter');
    const cleanupDialog = page.getByRole('dialog');
    await expect(cleanupDialog).toContainText('archive-3');
    await expect(cleanupDialog.getByRole('button', { name: zh ? '取消' : 'Cancel' })).toBeFocused();
    if (process.env.CM_TRIAL_SCREENSHOTS) await cleanupDialog.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'cleanup-' + locale + '-' + width + '.png') });
    await page.keyboard.press('Escape');
    await expect(cleanup).toBeFocused();
    assert.deepEqual(calls, []);
    if (zh && width === 1440) {
      await cleanup.click();
      await cleanupDialog.getByRole('button', { name: '确认永久清理' }).click();
      await expect(panel).toContainText('正在清理归档');
      cleanupState = 'failed';
      await page.evaluate(() => window.dispatchEvent(new Event('online')));
      await expect(panel).toContainText('清理未完成');
      await expect(cleanup).toHaveCount(0);
      cleanupState = 'complete';
      await page.evaluate(() => window.dispatchEvent(new Event('online')));
      await expect(panel).toContainText('清理任务已完成');
      assert.deepEqual(calls.splice(0), ['cleanup']);
    }
    await panel.getByRole('button', { name: zh ? '收起清理预览' : 'Hide cleanup preview' }).press('Enter');
    await expect(preview).toBeFocused();
    await panel.getByRole('button', { name: zh ? '下一页' : 'Next', exact: true }).click();
    await expect(panel.locator('li')).toHaveCount(1);
    await panel.getByRole('button', { name: zh ? '上一页' : 'Previous', exact: true }).click();
    if (zh) {
      await panel.getByRole('button', { name: '恢复备份时的数据（先预检） archive-0' }).press('Enter');
      await expect(page.getByText(/目标导入的密文摘要与交接单不一致/)).toBeVisible();
      await expect(page.getByRole('button', { name: '恢复到隔离环境', exact: true })).toBeDisabled();
      assert.deepEqual(calls, ['preflight']);
    }
    const check = panel.getByRole('button', { name: zh ? '恢复归档时的环境（先预检）' : 'Resume archived environment (check first)', exact: true });
    await check.press('Enter');
    if (locale === 'ja') {
      await expect(panel).toContainText('Task status unavailable');
      await page.evaluate(() => window.dispatchEvent(new Event('online')));
    }
    await expect(panel).toContainText(zh ? '读取并校验原备份包' : 'Read and verify the original backup');
    const resume = panel.getByRole('button', { name: zh ? '恢复归档时的环境' : 'Resume archived environment', exact: true });
    if (locale === 'de') {
      await expect(panel).toContainText('Check failed', { timeout: 9000 });
      await expect(resume).toHaveCount(0);
    } else {
      await expect(resume).toBeEnabled({ timeout: 9000 });
      if (process.env.CM_TRIAL_SCREENSHOTS) await panel.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'ready-' + locale + '-' + width + '.png') });
      await resume.press('Enter');
      const dialog = page.getByRole('dialog');
      await expect(dialog).toContainText('archive-0');
      if (process.env.CM_TRIAL_SCREENSHOTS) await dialog.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'dialog-' + locale + '-' + width + '.png') });
      await page.keyboard.press('Escape');
      await expect(resume).toBeFocused();
      assert.ok(!calls.includes('resume'));
      await resume.press('Enter');
      await dialog.getByRole('button', { name: zh ? '确认恢复归档环境' : 'Confirm resume' }).click();
      await expect(page.getByRole('status').filter({ hasText: zh ? '暂时无法连接' : 'Restoring the archived environment' })).toBeVisible();
      const login = page.getByRole('link', { name: zh ? '重新登录' : 'Sign in again' });
      await expect(login).toHaveCount(0);
      await expect(login).toHaveAttribute('href', '/login?restored=1', { timeout: 9000 });
      assert.ok(probes >= 2);
      if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'verified-' + locale + '-' + width + '.png') });
      assert.deepEqual(calls.slice(-2), ['check', 'resume']);
    }
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
    await page.close();
  }

  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const zh = locale === 'zh';
    const page = await browser.newPage({ viewport: { width, height: 960 }, reducedMotion: 'reduce' });
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    let state = zh ? 'error' : 'normal';
    const first = { id: 'a'.repeat(32), state: 'pending', ciphertext_sha256: 'b'.repeat(64), revision: 'c'.repeat(64),
      receipt_ms: 1798765200000, bytes: 49000001, lite: true };
    let copies = [first, { ...first, id: 'd'.repeat(32), state: 'verified', protected: true, archives: 2 }, { id: 'e'.repeat(32), state: 'incomplete' }];
    const calls = [];
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const request = route.request();
      const url = new URL(request.url());
      const endpoint = url.pathname.split('/').at(-1);
      if (request.method() !== 'GET') calls.push(endpoint);
      switch (endpoint) {
        case 'readiness': return route.fulfill({ json: { missing: ['trial_environment_source'], restore_missing: [], import_available: true,
          environment: { state: 'prepared', profile: { side: 'target', revision: 'fixture',
            source: { cluster: 'source', namespace: 'cm-drill-source', artifact_claim: 'backup-export' },
            target: { cluster: 'target', namespace: 'cm-drill-target', artifact_claim: 'backup-import' } } } } });
        case 'task': return route.fulfill({ json: { task: null } });
        case 'imports': {
          if (state === 'error') return route.fulfill({ status: 503, json: {} });
          if (state === 'empty') return route.fulfill({ json: emptyImports });
          await new Promise(resolve => setTimeout(resolve, 120));
          const filter = url.searchParams.get('filter');
          const items = copies.filter(copy => copy.id.includes(url.searchParams.get('q') || '') &&
            (!filter || (filter === 'issues' ? copy.state === 'incomplete' : filter === copy.state)));
          return route.fulfill({ json: { ...emptyImports, items, matched: items.length, total: copies.length, issues: 1, can_delete: state !== 'unknown', archive_protection_unknown: state === 'unknown',
            bytes: 98000002, verified: copies.filter(c => c.state === 'verified').length, last_status: 'succeeded', last_ms: first.receipt_ms,
            capacity: { total_bytes: 1073741824, available_bytes: 134217728, used_pct: 87 } } });
        }
        case 'preflight':
          assert.ok(url.pathname.endsWith(first.id + '/preflight'));
          return route.fulfill({ json: { backup_id: first.id, ciphertext_sha256: calls.filter(c => c === 'preflight').length === 1 ? '1'.repeat(64) : first.ciphertext_sha256, readback_verified: true } });
        case 'verify':
          assert.equal(request.headers()['if-match'], '"' + first.revision + '"');
          assert.equal(request.method(), 'POST');
          first.state = 'verified';
          first.checked_ms = first.receipt_ms;
          return route.fulfill({ json: first });
        case first.id:
          assert.equal(request.method(), 'DELETE');
          assert.equal(request.headers()['if-match'], '"' + first.revision + '"');
          copies = copies.slice(1);
          return route.fulfill({ status: 204 });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture);
    const section = page.locator('section[aria-labelledby="imports-title"]');
    const btn = name => section.getByRole('button', { name, exact: true });
    if (zh) {
      await expect(section.getByRole('alert')).toBeVisible();
      state = 'empty';
      await btn('重试').click();
      await expect(section).toContainText('尚未导入备份');
      state = 'normal';
      await page.evaluate(() => window.dispatchEvent(new Event('online')));
    }
    const rows = section.locator('tbody tr');
    await expect(rows).toHaveCount(3);
    await expect(section).toContainText('87%');
    await expect(rows.nth(1)).toContainText(zh ? '2 个归档环境使用中' : 'Used by archived environments (2)');
    await expect(rows.nth(1).getByRole('button', { name: zh ? '删除副本' : 'Delete copy' })).toHaveCount(0);
    if (process.env.CM_TRIAL_SCREENSHOTS) await section.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'copies-' + width + '.png') });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'imports-' + width + '.png'), fullPage: true });
    await expect(rows.first().locator('td').nth(1)).toHaveText(zh ? '待校验' : 'Unchecked');
    const details = btn((zh ? '副本详情 ' : 'Copy details ') + first.id);
    await details.press('Enter');
    await expect(page.getByRole('dialog')).toContainText(first.ciphertext_sha256);
    await page.keyboard.press('Escape');
    await expect(details).toBeFocused();
    if (zh) {
      state = 'unknown';
      await page.evaluate(() => window.dispatchEvent(new Event('online')));
      await expect(section).toContainText('已暂停删除副本');
      await expect(rows.first().getByRole('button', { name: '删除副本' })).toBeDisabled();
      state = 'normal';
      delete copies[1].archives;
      await page.evaluate(() => window.dispatchEvent(new Event('online')));
      await expect(rows.nth(1)).toContainText('当前恢复使用中');
      await expect(rows.nth(2).getByRole('button', { name: '删除副本' })).toBeDisabled();
      await btn('异常').click();
      await expect(rows).toHaveCount(1);
      await btn('全部').click();
      await btn('搜索备份 ID').click();
      const box = section.getByPlaceholder('搜索备份 ID');
      await expect(box).toBeFocused();
      await box.fill('aaaa');
      await expect(rows).toHaveCount(1);
      await box.press('Escape');
      await expect(btn('搜索备份 ID')).toBeFocused();
      await expect(rows).toHaveCount(3);
      await rows.first().getByRole('button', { name: '校验', exact: true }).click();
      await expect(btn('重新校验')).toBeVisible();
      await rows.first().getByRole('button', { name: '选择并预检' }).click();
      await expect(page.getByText(/目标导入的密文摘要与交接单不一致/)).toBeVisible();
      await expect(page.getByRole('button', { name: '恢复到隔离环境', exact: true })).toBeDisabled();
      await page.getByRole('button', { name: '检查此备份', exact: true }).click();
      await expect(page.getByText('产物读回和恢复内容预检通过', { exact: true })).toBeVisible();
      const del = rows.first().getByRole('button', { name: '删除副本' });
      await del.click();
      await expect(page.getByRole('dialog')).toContainText(first.id);
      await page.keyboard.press('Escape');
      await expect(del).toBeFocused();
      assert.deepEqual(calls, ['verify', 'preflight', 'preflight']);
      await del.click();
      await page.getByRole('dialog').getByRole('button', { name: '删除副本' }).click();
      await expect(rows).toHaveCount(2);
      await expect(page.getByText('产物读回和恢复内容预检通过', { exact: true })).toHaveCount(0);
      assert.deepEqual(calls, ['verify', 'preflight', 'preflight', first.id]);
    }
    await page.close();
  }

  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const page = await browser.newPage({ viewport: { width, height: 960 }, reducedMotion: 'reduce' });
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    const zh = locale === 'zh';
    const id = 'f'.repeat(32);
    const digest = 'a'.repeat(64);
    let task = null;
    let offline = false;
    let submitted = 0;
    let result = { backup_id: id, readback_verified: false };
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const url = new URL(route.request().url());
      switch (url.pathname.split('/').at(-1)) {
        case 'readiness': return route.fulfill({ json: { missing: ['trial_environment_source'], restore_missing: [], import_available: true,
          environment: { state: 'prepared', profile: { side: 'target', revision: 'fixture', source: {}, target: {} } } } });
        case 'task': return offline ? route.fulfill({ status: 503, json: {} }) : route.fulfill({ json: { task } });
        case 'imports': return route.fulfill({ json: emptyImports });
        case 'preflight': return route.fulfill({ json: result });
        case 'restore':
          assert.equal(url.searchParams.get('expected_ciphertext_sha256'), digest);
          submitted++;
          if (submitted === 1 && zh) return route.fulfill({ status: 503, json: {} });
          task = { id: '7'.repeat(32), backup_id: id, stage: 'restore_workspace_files', readback_verified: true, status: 'running',
            progress: { completed: 4202, total: 4202 } };
          return route.fulfill({ status: 202, json: task });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture);
    const input = page.getByRole('textbox', { name: zh ? '备份 ID' : 'Backup ID', exact: true });
    const button = name => page.getByRole('button', { name, exact: true });
    const check = button(zh ? '检查此备份' : 'Check this backup');
    const restore = button(zh ? '恢复到隔离环境' : 'Restore to isolated target');
    const passed = page.getByText(zh ? '产物读回和恢复内容预检通过' : 'Artifact readback and restore content checks passed', { exact: true });
    const snapshot = async name => {
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
      if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, name + '-' + width + '.png'), fullPage: true });
    };
    await input.fill(id);
    await check.press('Enter');
    await expect(page.getByText(zh ? /无法确认备份读回结果/ : /Could not confirm readback/)).toBeVisible();
    await expect(passed).toHaveCount(0);
    await expect(restore).toBeDisabled();
    if (zh) {
      result = { backup_id: id, readback_verified: true, ciphertext_sha256: 'bad' };
      await check.click();
      await expect(page.getByText('bad', { exact: true })).toBeVisible();
      await expect(restore).toBeDisabled();
      result = { backup_id: '8'.repeat(32), readback_verified: true, ciphertext_sha256: digest };
      await check.click();
      await expect(page.getByText(/预检返回了另一份备份/)).toBeVisible();
      await expect(restore).toBeDisabled();
    }
    result = { backup_id: id, readback_verified: true, ciphertext_sha256: digest, missing: 'workspace_files',
      workspace_capacity: { reference_bytes: 1048576, lite_archive: true } };
    await check.click();
    await expect(page.getByText(zh ? /工作区文件处理失败/ : /Workspace file operation failed/)).toBeVisible();
    await expect(restore).toBeDisabled();
    await expect(page.getByText(zh ? '可用空间未知' : 'Free space unknown')).toBeVisible();
    await snapshot('blocked');
    result.missing = 'restore_target_migrations';
    await check.click();
    await expect(page.getByText(zh ? /恢复库缺少当前版本所需的迁移/ : /restore database is missing required migrations/)).toBeVisible();
    await expect(restore).toBeDisabled();
    await expect(passed).toHaveCount(0);
    await snapshot('migrations');
    result.missing = 'restore_target_migrations_unavailable';
    await check.click();
    await expect(page.getByText(zh ? /无法核对恢复库的迁移记录/ : /Could not verify restore database migrations/)).toBeVisible();
    await expect(restore).toBeDisabled();
    delete result.missing;
    result.workspace_capacity.available_bytes = 0;
    await check.click();
    await expect(page.getByText(zh ? /可用空间可能不足/ : /Space may be insufficient/)).toBeVisible();
    await expect(page.getByText(/1\.0 MiB/)).toBeVisible();
    await expect(restore).toBeEnabled();
    await expect(passed).toHaveCount(0);
    await expect(page.getByText(zh ? /工作区空间待确认/ : /Check available workspace storage/)).toBeVisible();
    await snapshot('capacity');
    result.workspace_capacity.available_bytes = 2097152;
    await check.click();
    await expect(passed).toBeVisible();
    await expect(page.getByText(/2\.0 MiB/)).toBeVisible();
    await expect(page.getByText(/可用空间可能不足|Space may be insufficient/)).toHaveCount(0);
    if (zh) {
      await restore.click();
      await expect(page.getByText(/无法确认恢复请求/)).toBeVisible();
      await expect(restore).toBeDisabled();
      await expect(passed).toHaveCount(0);
      await check.click();
      await expect(passed).toBeVisible();
    }
    await restore.click();
    await expect(page.getByText(zh ? /已写入工作区 4202/ : /Workspaces written 4202/)).toBeVisible();
    if (zh) {
      offline = true;
      await expect(page.getByText(/暂时无法更新恢复任务/)).toBeVisible({ timeout: 8000 });
      offline = false;
    }
    task = { ...task, stage: 'verify_workspace_files', progress: { total: 4202, completed: 2101 } };
    await expect(page.getByText(zh ? /已复核工作区 2101/ : /Workspaces verified 2101/)).toBeVisible({ timeout: 8000 });
    await expect(page.getByRole('progressbar', { name: zh ? '复核工作区文件' : 'Verify workspace files' })).toBeVisible();
    await expect(page.getByText('50%', { exact: true })).toBeVisible();
    await expect(page.getByText(/暂时无法更新恢复任务/)).toHaveCount(0);
    await snapshot('progress');
    task = { ...task, status: 'failed', error: 'failed', restore_checks: [{ kind: 'workspace_files', passed: false }], progress: { ...task.progress, instance_id: '8201' } };
    await expect(page.getByRole('alert').filter({ hasText: zh ? /工作区复核未完成/ : /Workspace verification did not finish/ })).toBeVisible({ timeout: 8000 });
    await expect(page.getByText(/#8201/)).toBeVisible();
    await expect(page.getByText(zh ? '数据一致性检查' : 'Data consistency checks')).toBeVisible();
    await expect(page.getByRole('progressbar')).toHaveCount(0);
    assert.equal(submitted, zh ? 2 : 1);
    await expect(page.getByText(zh ? '独立读回校验通过' : 'Independent readback verified', { exact: true })).toHaveCount(0);
    await snapshot('diagnosis');
    await page.close();
  }
  console.log('Restore preflight, stale status, verification progress and failure diagnostics passed');

  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const page = await browser.newPage({ viewport: { width, height: 960 }, reducedMotion: 'reduce' });
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    const zh = locale === 'zh';
    const copy = { id: 'a'.repeat(32), revision: 'b'.repeat(64), ciphertext_sha256: 'c'.repeat(64), state: 'verified', bytes: 44999999, lite: true };
    const successful = { id: '1'.repeat(32), backup_id: copy.id, status: 'succeeded', stage: 'done', kind: 'restore', actor_id: 7,
      started_ms: 1798765200000, finished_ms: 1798765265000, ciphertext_sha256: copy.ciphertext_sha256, readback_verified: true,
      restore_checks: [{ kind: 'workspace_files', passed: true }, { kind: 'database', passed: true }],
      counts: { users: 1103, instances: 4202, technical_only: 98765 }, progress: { completed: 4202, total: 4202 } };
    const records = [successful, { ...successful, id: '2'.repeat(32), status: 'failed', error: 'failed', stage: 'verify_workspace_files',
        restore_checks: [{ kind: 'workspace_files', passed: false }],
        progress: { total: 4202, completed: 201, instance_id: '7203' } },
      { ...successful, id: '3'.repeat(32), status: 'unknown', retryable: true, restore_checks: undefined, finished_ms: undefined, name: 'Long'.repeat(20) },
      { ...successful, id: '4'.repeat(32), kind: 'reset_restore', backup_id: undefined }];
    let offline = zh;
    let issue = 'unknown';
    const requests = [];
    const writes = [];
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const url = new URL(route.request().url());
      if (route.request().method() !== 'GET') writes.push(url.pathname);
      switch (url.pathname.split('/').at(-1)) {
        case 'readiness': return route.fulfill({ json: { missing: ['trial_environment_source'], restore_missing: [], import_available: true,
          environment: { state: 'prepared', profile: { side: 'target', revision: 'fixture', source: {}, target: {} } } } });
        case 'alerts':
          if (issue === 'offline') return route.fulfill({ status: 503, json: {} });
          return issue ? route.fulfill({ json: { restore_issue: issue } }) : route.fulfill({ status: 204 });
        case 'imports': return route.fulfill({ json: { ...emptyImports, items: [copy], total: 1, verified: 1, matched: 1, bytes: copy.bytes } });
        case 'task': return route.fulfill({ json: { task: null } });
        case 'preflight': return route.fulfill({ json: { backup_id: copy.id, ciphertext_sha256: copy.ciphertext_sha256, ready: false, issues: ['target_not_empty'] } });
        case 'history': {
          const q = url.searchParams.get('q')?.toLowerCase() || '';
          const result = url.searchParams.get('result');
          const number = Number(url.searchParams.get('page'));
          requests.push([q, result, number]);
          if (offline) return route.fulfill({ status: 503, json: {} });
          const items = records.filter(item => (item.id.includes(q) || item.backup_id?.includes(q)) &&
            (!result || (result === 'reset' ? item.kind === 'reset_restore' : item.kind === 'restore' && item.status === result)));
          return route.fulfill({ json: { items: number === 2 ? [items.at(-1)] : items, more: number === 1 && !result && q === copy.id } });
        }
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture);
    const history = page.locator('details').filter({ has: page.locator('summary').filter({ hasText: zh ? '备份与恢复记录' : 'Backup and restore history' }) });
    const btn = name => history.getByRole('button', { name, exact: true });
    const rows = history.locator(':scope > details');
    const search = history.getByPlaceholder(zh ? '搜索备份或任务 ID' : 'Search backup or task ID');
    const snapshot = async name => {
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
      if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, name + '-' + width + '.png'), fullPage: true });
    };
    await page.locator('tbody').getByRole('button', { name: zh ? '恢复记录' : 'History', exact: true }).press('Enter');
    await expect(search).toHaveValue(copy.id);
    if (zh) {
      await expect(history.getByRole('alert')).toContainText('记录读取失败');
      offline = false;
      await btn('重试').click();
    }
    await expect(rows).toHaveCount(3);
    assert.deepEqual(requests.at(-1), [copy.id, null, 1]);
    await rows.first().locator('summary').first().click();
    const download = async id => {
      const next = page.waitForEvent('download');
      await btn(zh ? '下载恢复记录' : 'Download restore record').click();
      const file = await next;
      assert.equal(file.suggestedFilename(), 'restore-' + id + '.txt');
      const stream = await file.createReadStream();
      const buffers = [];
      for await (const part of stream) buffers.push(part);
      const content = Buffer.concat(buffers).toString('utf8');
      assert.ok(content.includes(id) && content.includes(copy.id));
      assert.ok(!content.includes(copy.ciphertext_sha256) && !content.includes('technical_only'));
      return content;
    };
    const text = await download(successful.id);
    await expect(rows.first().getByText(zh ? '数据库记录' : 'Database records', { exact: true })).toBeVisible();
    assert.match(text, zh ? /数据库记录\s+通过/ : /Database records\s+Passed/);
    assert.ok(text.includes(zh ? '恢复成功' : 'Restore succeeded') && text.includes('4,202') && text.includes('1,103'));
    await expect(rows.first().getByText(zh ? /个账号 ·/ : /accounts ·/)).toBeVisible();
    await expect(rows.first().getByText(/SHA-256/)).toBeHidden();
    await rows.first().getByText(zh ? '任务编号与校验信息' : 'Task ID and verification', { exact: true }).click();
    await expect(rows.first().getByText(/SHA-256/)).toBeVisible();
    await rows.first().getByText(zh ? '任务编号与校验信息' : 'Task ID and verification', { exact: true }).click();
    await snapshot('records');
    if (zh) {
      await btn('下一页').click();
      await expect(rows).toHaveCount(1);
      assert.deepEqual(requests.at(-1), [copy.id, null, 2]);
      await btn('恢复失败').click();
      await expect(rows.first().locator('summary').first()).toContainText('失败');
      assert.deepEqual(requests.at(-1), [copy.id, 'failed', 1]);
      await rows.first().locator('summary').first().click();
      const failed = await download(records[1].id);
      assert.match(failed, /工作区文件\s+未通过/);
      assert.ok(!failed.includes('数据库记录'));
      assert.ok(failed.includes('复核未完成') && failed.includes('#7203') && !failed.includes('1,103'));
      await btn('状态待确认').click();
      await expect(rows.first().locator('summary').first()).toContainText('状态待确认');
      await rows.first().locator('summary').first().click();
      await expect(history).toContainText('未找到运行中的对应任务');
      await expect(btn('下载恢复记录')).toHaveCount(0);
      await search.fill('wrong');
      await expect(history.getByRole('alert')).toContainText('请输入备份或任务 ID');
      await search.fill('FFFF');
      await expect(history.getByRole('status')).toContainText('没有符合条件');
      await search.press('Escape');
      await expect(btn('搜索备份或任务 ID')).toBeFocused();
      await btn('清空操作记录').click();
      await expect(rows.first().locator('summary').first()).toContainText('清空隔离恢复数据');
      await page.getByRole('button', { name: '查看全部恢复记录' }).click();
      await expect(rows).toHaveCount(4);
      await btn('搜索备份或任务 ID').click();
      await search.fill('2222');
      await expect(rows).toHaveCount(1);
      await expect(rows.first().locator('summary').first()).toContainText('失败');
    }
    assert.deepEqual(writes, []);
    const findAlert = page.getByText(({ zh: '查看相关记录', en: 'View related records', ja: '関連履歴を表示', ko: '관련 기록 보기', de: 'Zugehörige Einträge anzeigen' })[locale], { exact: true });
    const syncAlert = async nextIssue => {
      issue = nextIssue;
      const next = page.waitForResponse(response => response.url().endsWith('/trial/alerts'));
      await page.evaluate(() => { window.dispatchEvent(new Event('offline')); window.dispatchEvent(new Event('online')); });
      await next;
    };
    if (zh) {
      await syncAlert('failed');
      await expect(page.getByText('最近一次恢复失败', { exact: false }).first()).toBeVisible();
      await findAlert.press('Enter');
      await expect(search).toHaveCount(0);
      await expect(btn('恢复失败')).toHaveAttribute('aria-pressed', 'true');
      await expect(rows).toHaveCount(1);
      assert.deepEqual(requests.at(-1), ['', 'failed', 1]);
      await syncAlert('reset_failed');
      await expect(page.getByText(/上次清空恢复数据失败/)).toBeVisible();
      await findAlert.click();
      await expect(btn('清空操作记录')).toHaveAttribute('aria-pressed', 'true');
      await expect(rows.first().locator('summary').first()).toContainText('清空隔离恢复数据');
      await syncAlert('offline');
      await expect(page.getByText(/无法更新恢复提醒/)).toBeVisible();
      await expect(findAlert).toBeVisible();
      issue = '';
      await page.getByRole('button', { name: '重试', exact: true }).click();
      await expect(findAlert).toHaveCount(0);
      await syncAlert('unknown');
    }
    await expect(findAlert).toBeVisible();
    if (process.env.CM_TRIAL_SCREENSHOTS) await findAlert.locator('../..').screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'target-alert-' + width + '.png') });
    await findAlert.press('Enter');
    await expect(history.locator(':scope > summary')).toBeFocused();
    await expect(search).toHaveCount(0);
    await expect(btn(zh ? '状态待确认' : 'Status unknown')).toHaveAttribute('aria-pressed', 'true');
    await expect(rows).toHaveCount(1);
    await expect(rows.first().locator('summary').first()).toContainText(zh ? '状态待确认' : 'Status unknown');
    await rows.first().locator('summary').first().click();
    const recheck = btn(zh ? '仅重新预检原备份' : 'Recheck original backup only');
    await expect(recheck).toBeEnabled();
    await expect(rows.first()).not.toContainText(zh ? '已完成' : 'Completed');
    if (process.env.CM_TRIAL_SCREENSHOTS) await history.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'interrupt-target-' + width + '.png') });
    await recheck.press('Enter');
    await expect.poll(() => writes).toEqual(['/api/v1/admin/system-backup/trial/backups/' + copy.id + '/preflight']);
    await expect(page.locator('#trial-check-backup')).toBeFocused();
    assert.equal(writes.length, 1);
    await page.close();
  }
  console.log('Restore history search, filters, pagination, retry and text downloads passed');

  const storageFixture = {
    scope: 'scheduled', revision: '', keep_count: 7, keep_days: 0, archive_bytes: 3145728, warning_pct: 80, automatic: false,
    capacity: { total_bytes: 104857600, available_bytes: 10485760, used_pct: 90 },
  };
  const verificationFixture = {
    enabled: false, time: '03:00', weekday: -1, revision: '', next_ms: 0, issues: [],
    verified_count: 0, changed_count: 0, unavailable_count: 0,
  };
  const overviewFixture = {
    retained: 18, scheduled: 11, locked: 2, rechecked: 9, last_success_ms: 1798765200000, last_failure_ms: 1798765300000,
    recent_success: 5, recent_failure: 3, changed: 1, unavailable: 2, deleting: 1,
  };
  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320], ['zh', 390]]) {
    const zh = locale === 'zh';
    const page = await browser.newPage({ viewport: { width, height: 960 }, reducedMotion: 'reduce' });
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    let installed = false, saves = 0, reject = true, unavailable = zh;
    let expiry = { policy: { keep: 7, days: 30, automatic: false }, revision: '21', can_expire: true };
    await page.addInitScript(() => {
      window.notes = [];
      window.Notification = class {
        static async requestPermission() { return 'granted'; }
        constructor(title, options) { window.notes.push([title, options.body]); }
      };
    });
    const identity = { kind: 'clawmanager.source-setup.v1', database: 'cm_site', namespace: 'cm-drill-site', server_uuid: '11111111-2222-4333-8444-555555555555', migration_catalog_sha256: 'a'.repeat(64) };
    const config = { managed: true, enabled: false, endpoint: 'storage-' + 'x'.repeat(44) + '.example.org:9000', revision: '20', bucket: '', region: '' };
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const req = route.request();
      const op = new URL(req.url()).pathname.split('/').at(-1);
      if (op === 'readiness') return route.fulfill({ json: installed ? { missing: [], environment: { state: 'prepared', profile: {
        side: 'source', revision: 'v1', deferred_target: true, source: { offsite_secret: 'trial-offsite' }, target: {},
      } } } : { setup_available: true, environment: { state: 'unregistered' } } });
      if (op === 'discovery') {
        if (unavailable) return route.fulfill({ status: 503, json: { code: 'database' } });
        return route.fulfill({ json: identity });
      }
      if (op === 'alerts') return route.fulfill({ json: { failed: true, offsite_issues: 1 } });
      if (req.url().endsWith('/offsite/retention/preview')) {
        assert.equal(req.postDataJSON().policy.automatic, true);
        return route.fulfill({ json: { ids: ['c'.repeat(32)], bytes: 1234, preview: 'checked' } });
      }
      if (req.url().endsWith('/offsite/retention')) {
        if (req.method() === 'PUT') {
          const input = req.postDataJSON();
          assert.equal(input.preview, 'checked');
          expiry = { ...expiry, policy: input.policy, revision: '22' };
          config.revision = '22';
        }
        return route.fulfill({ json: expiry });
      }
      if (op === 'offsite' && req.method() === 'GET') return route.fulfill({ json: config });
      if (op === 'offsite' || op === 'test') {
        const input = req.postDataJSON();
        assert.equal(input.revision, '20');
        assert.equal(input.endpoint, undefined);
        assert.equal(input.bucket, 'dr-data');
        if (reject) return route.fulfill({ status: 422, json: { code: 'versioning' } });
        if (op === 'offsite') {
          assert.equal(req.method(), 'PUT');
          saves++;
          Object.assign(config, { revision: '21', enabled: true, bucket: input.bucket, region: input.region });
        }
        return route.fulfill({ json: { ...config, verified: true } });
      }
      return route.fulfill({ json: op === 'overview' ? overviewFixture : { task: null } });
    });
    await page.goto(origin + fixture, { waitUntil: 'domcontentloaded', timeout: 90000 });
    if (zh) {
      await expect(page.getByText(/无法读取当前环境/)).toBeVisible({ timeout: 30000 });
      unavailable = false;
      await page.getByRole('button', { name: '重试' }).press('Enter');
    }
    const set = (name, value) => page.locator('input[name="' + name + '"]').fill(value, { timeout: 20000 });
    await set('cluster', 'test-cluster');
    await set('artifact_claim', 'archive');
    await set('owner_dsn_secret', 'mysql-owner');
    await set('ca_configmap', 'storage-ca');
    await set('workspace_claim', 'manual');
    await set('schedule_workspace_claim', 'manual');
    await page.getByText(zh ? '接入 S3 或 MinIO 异地存储' : 'Connect S3 or MinIO storage').click();
    await set('offsite_endpoint', 'storage.example.org:9000');
    const download = page.getByRole('button', { name: zh ? '下载接入文件' : 'Download setup file' });
    await download.press('Enter');
    await expect(page.getByRole('alert')).toContainText(zh ? '不同的 PVC' : 'separate claims');
    await set('schedule_workspace_claim', 'live');
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'setup-' + locale + width + '.png'), fullPage: true });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'setup overflow ' + width);
    const pending = page.waitForEvent('download', { timeout: 8000 });
    await download.press('Enter');
    const file = await pending;
    const saved = JSON.parse(await (await import('node:fs/promises')).readFile(await file.path(), 'utf8'));
    assert.deepEqual(saved, { ...identity, cluster: 'test-cluster', artifact_claim: 'archive', workspace_claim: 'manual', schedule_workspace_claim: 'live',
      ca_configmap: 'storage-ca', owner_dsn_secret: 'mysql-owner', offsite_endpoint: 'storage.example.org:9000' });
    await page.getByRole('button', { name: zh ? '从备份恢复' : 'Recover from backup' }).press('Enter');
    await set('cluster', 'site-b');
    await set('artifact_claim', 'import');
    await set('workspace_claim', 'restored');
    await set('instance_storage_class', 'isolated');
    await set('owner_dsn_secret', 'mysql-owner');
    await set('ca_configmap', 'storage-ca');
    await set('recovery_endpoint', 'objects.example.org');
    await page.getByRole('checkbox', { name: /已确认目标|The recovery namespace/ }).check({ force: true });
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'target-' + locale + width + '.png'), fullPage: true });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'target overflow ' + width);
    const targetPending = page.waitForEvent('download', { timeout: 8000 });
    await download.press('Enter');
    const targetFile = await targetPending;
    const target = JSON.parse(await (await import('node:fs/promises')).readFile(await targetFile.path(), 'utf8'));
    assert.equal(target.kind, 'clawmanager.target-setup.v1');
    assert.equal(target.database, 'cm_drill_trial_restore');
    assert.equal(target.recovery_endpoint, 'objects.example.org');
    assert.equal(target.schedule_workspace_claim, undefined);
    installed = true;
    await page.getByRole('button', { name: zh ? '检查接入状态' : 'Check setup status' }).press('Enter');
    const edit = page.getByRole('button', { name: zh ? '配置异地存储' : 'Configure storage' });
    await edit.press('Enter');
    await expect(page.locator('input[name="bucket"]')).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(edit).toBeFocused();
    await edit.press('Enter');
    await set('bucket', 'dr-data');
    await set('access_key', 'fixture');
    await set('secret_key', 'private-test-only');
    const test = page.getByRole('button', { name: zh ? '测试连接' : 'Test connection' });
    await test.click();
    await expect(page.getByText(zh ? /请先在存储桶/ : /Enable bucket versioning/)).toBeVisible();
    assert.equal(saves, 0);
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'storage-' + locale + width + '.png'), fullPage: true });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'config overflow ' + width);
    reject = false;
    await test.click();
    await expect(page.getByText(zh ? /连接正常/ : /Connected\./)).toBeVisible();
    assert.equal(saves, 0);
    await page.getByRole('button', { name: zh ? '验证并启用' : 'Verify and enable' }).click();
    const rotate = page.getByRole('button', { name: zh ? '更换访问密钥' : 'Rotate credentials' });
    await expect(rotate).toBeVisible();
    assert.equal(saves, 1);
    await page.getByRole('button', { name: /开启备份异常桌面提醒|Enable desktop backup alerts/ }).click();
    await expect.poll(() => page.evaluate(() => window.notes.length)).toBe(1);
    const policy = page.locator('details').filter({ hasText: /异地保留策略|Offsite retention/ }).first();
    await policy.locator('summary').first().press('Enter');
    await policy.getByRole('checkbox').press('Space');
    const confirm = policy.getByRole('button', { name: /确认并启用自动清理|Confirm automatic expiry/ });
    await expect(confirm).toBeDisabled();
    await policy.getByRole('button', { name: /预览异地清理|Preview expiry/ }).press('Enter');
    await expect(policy.getByText('c'.repeat(32))).toBeVisible();
    if (process.env.CM_TRIAL_SCREENSHOTS) await policy.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'policy-' + locale + width + '.png') });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'expiry overflow ' + width);
    await confirm.press('Enter');
    await expect.poll(() => expiry.policy.automatic).toBe(true);
    await rotate.click();
    await expect(page.locator('input[name="secret_key"]')).toHaveValue('');
    assert.equal(await page.locator('input[name="bucket"]').isEditable(), false);
    assert.deepEqual(errors, []);
    await page.close();
  }
  console.log('First registration and managed offsite settings passed');

  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 390], ['zh', 390]]) {
    const page = await browser.newPage({ viewport: { width, height: 920 }, reducedMotion: 'reduce' });
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    const source = { cluster: 'source', namespace: 'original', artifact_claim: 'export' };
    const target = { cluster: 'recovery', namespace: 'cm-drill-new', artifact_claim: 'import' };
    const pick = { backup_id: 'e'.repeat(32), version: 'version'.repeat(80), size: 12345678, revision: '17' };
    const posts = [];
    let body;
    let stage = 0;
    let release;
    const loading = new Promise(resolve => { release = resolve; });
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const url = new URL(route.request().url());
      const action = url.pathname.split('/').at(-1);
      if (route.request().method() === 'POST') posts.push(action);
      switch (action) {
        case 'imports': return route.fulfill({ json: { items: [], total: 0, matched: 0, page: 1, verified: 0, issues: 0, bytes: 0, can_delete: false } });
        case 'task': return route.fulfill({ json: { task: null } });
        case 'readiness': return route.fulfill({ json: { restore_missing: [], recovery_store: true, import_available: true,
          missing: ['trial_environment_source'], environment: { state: 'prepared', profile: { revision: 'fixture', side: 'target', source, target } } } });
        case 'offsite': return route.fulfill({ json: { managed: true, enabled: true, revision: '17',
          endpoint: 'storage.example.org:9000', region: 'us-east-1', bucket: 'copies' } });
        case 'backups': {
          await loading;
          if (stage === 0) return route.fulfill({ status: 502, json: { code: 'listing' } });
          if (stage === 1) return route.fulfill({ json: { items: [], next: '' } });
          const older = url.searchParams.has('before');
          return route.fulfill({ json: { items: [{ ...pick, version: older ? 'older' : pick.version, uploaded_ms: 1798765300000 }],
            next: older ? '' : 'a'.repeat(116) } });
        }
        case 'import':
          body = route.request().postDataJSON();
          return route.fulfill({ json: { kind: 'clawmanager.trial-restore-handoff.v1', source, target,
            backup_id: pick.backup_id, ciphertext_sha256: 'f'.repeat(64) } });
        case 'preflight': return route.fulfill({ json: { backup_id: pick.backup_id, ciphertext_sha256: 'f'.repeat(64),
          readback_verified: true, counts: { users: 4, instances: 3 } } });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture);
    const panel = page.locator('[aria-labelledby="offsite-title"]').first();
    await expect(panel.getByText(/正在读取异地备份|Loading offsite/)).toBeVisible();
    release();
    await expect(panel.getByText(/无法读取异地备份|Cannot list backups/)).toBeVisible();
    stage = 1;
    await panel.getByRole('button', { name: /重新读取|Reload/ }).press('Enter');
    await expect(panel.getByText(/还没有可导入|No copies/)).toBeVisible();
    stage = 2;
    await panel.getByRole('button', { name: /查询最新备份|Check for new/ }).click();
    await panel.getByRole('button', { name: /下一页|Next/ }).click();
    await expect(panel.getByText('older').filter({ visible: true })).toBeVisible();
    await panel.getByRole('button', { name: /上一页|Previous/ }).click();
    await expect(panel.getByText(pick.version).filter({ visible: true })).toBeVisible();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'recovery overflow ' + width);
    if (process.env.CM_TRIAL_SCREENSHOTS) await panel.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'reader-' + width + '.png') });
    const importButton = panel.getByRole('button', { name: /导入并预检|Import and check/ });
    await expect(importButton).toBeInViewport();
    await importButton.press('Enter');
    await expect.poll(() => posts.join(',')).toBe('import,preflight');
    assert.deepEqual(body, pick);
    await page.close();
  }

  for (const [locale, width, failure, verified] of [
    ['zh', 1440, '异地复制失败', '异地副本校验通过'], ['en', 1280, 'Offsite copy failed', 'Offsite copy verified'],
    ['ja', 768, '遠隔コピーに失敗', '遠隔コピーの検証完了'], ['ko', 390, '원격 복사에 실패', '원격 사본 확인 완료'],
    ['de', 320, 'Externe Kopie fehlgeschlagen', 'Externe Kopie geprüft'],
  ]) {
    const zh = locale === 'zh';
    const page = await browser.newPage({ viewport: { width, height: 950 }, reducedMotion: 'reduce' });
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    const entry = { id: 'a'.repeat(32), backup_id: 'a'.repeat(32), kind: 'backup', status: 'succeeded', stage: 'done',
      started_ms: 1798765200000, finished_ms: 1798765300000, readback_verified: true, actor_id: 7,
      ciphertext_sha256: 'f'.repeat(64), archive: 'verified', offsite: { status: 'failed' } };
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const replies = {
        readiness: { missing: [], environment: { state: 'prepared', profile: { side: 'source', revision: 'fixture',
          deferred_target: true, source: { lite_site_snapshot_uid: 'snapshot', offsite_secret: 'backup-offsite' }, target: {} } } },
        task: { task: entry }, history: { items: [entry], more: false }, overview: overviewFixture,
        offsite: { managed: false, enabled: true, endpoint: 'storage.site:9000', bucket: 'trial-dr', region: 'us-east-1' },
        retention: storageFixture, verification: verificationFixture, schedule: verificationFixture,
      };
      await route.fulfill({ json: replies[new URL(route.request().url()).pathname.split('/').at(-1)] || {} });
    });
    await page.goto(origin + fixture, { waitUntil: 'domcontentloaded', timeout: 90000 });
    await expect(page.getByText(failure)).toBeVisible({ timeout: 30000 });
    await expect(page.getByText(zh ? '本地备份校验通过' : 'Local backup verified')).toBeVisible();
    await page.getByText(zh ? '备份与恢复记录' : 'Backup and restore history', { exact: true }).press('Enter');
    const row = page.locator('summary').filter({ hasText: failure });
    await row.press('Enter');
    await expect(page.getByRole('button', { name: zh ? '删除归档' : 'Delete archive' })).toHaveCount(0);
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'offsite-' + width + '.png'), fullPage: true });
    entry.offsite = { status: 'verified', version: 'v'.repeat(160), sha256: 'c'.repeat(64) };
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    await expect(page.locator('summary').filter({ hasText: verified })).toBeVisible();
    await expect(page.getByRole('button', { name: zh ? '删除归档' : 'Delete archive' })).toBeVisible();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'offsite overflow at ' + width);
    await page.close();
  }
  console.log('Offsite protection and recovery passed');
  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const zh = locale === 'zh';
    const page = await browser.newPage({ viewport: { width, height: 950 }, reducedMotion: 'reduce' });
    let state = zh ? 'failed' : 'normal';
    let auditFail = zh;
    const filters = [];
    let retries = 0;
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const url = new URL(route.request().url());
      switch (url.pathname.split('/').at(-1)) {
        case 'readiness': return route.fulfill({ json: { missing: [], environment: { state: 'prepared', profile: {
          side: 'source', revision: 'fixture', source: { lite_site_snapshot_uid: 'snapshot' }, target: {},
        } } } });
        case 'task': return route.fulfill({ json: { task: null } });
        case 'audit': {
          if (auditFail) { auditFail = false; return route.fulfill({ status: 503, json: {} }); }
          const filter = url.searchParams.get('filter');
          const before = url.searchParams.get('before');
          const base = { at_ms: 1798765200000, actor_id: 17, result: 'succeeded', automatic: false, details: {} };
          const rows = [
            { ...base, seq: '9007199254740994', action: 'download', object_id: 'a'.repeat(32) },
            { ...base, seq: '9007199254740993', action: 'retention', details: { enabled: false, scope: 'all', days: 3650, keep: 100, warning: 80 } },
          ];
          if (before) return route.fulfill({ json: { items: before === rows[1].seq ? [
            { ...base, seq: '8', action: 'prune', result: 'failed', object_id: 'b'.repeat(32), automatic: true },
          ] : [], more: false } });
          if (filter) return route.fulfill({ json: { items: filter === 'download' ? rows.slice(0, 1) : filter === 'policy' ? rows.slice(1) : [], more: false } });
          return route.fulfill({ json: { items: rows, more: true } });
        }
        case 'retry':
          assert.equal(route.request().method(), 'POST');
          assert.ok(url.pathname.endsWith('/history/' + 'a'.repeat(32) + '/retry'));
          retries++;
          return route.fulfill({ status: 202, json: {} });
        case 'history': {
          const filter = url.searchParams.get('filter');
          filters.push([filter, url.searchParams.get('page')]);
          return route.fulfill({ json: { items: filter ? [{ id: 'a'.repeat(32), kind: 'backup', retryable: filter === 'unknown', status: filter === 'unknown' ? 'unknown' : filter === 'failed' ? 'failed' : 'succeeded',
            stage: 'done', readback_verified: filter !== 'failed', locked_by: filter === 'locked' ? 7 : undefined,
            archive: filter === 'issues' ? 'changed' : undefined, name: filter + '-record', started_ms: 1798765200000, actor_id: 7 }] : [], more: false } });
        }
        case 'retention': return route.fulfill({ json: { ...storageFixture, warning_pct: 98 } });
        case 'verification':
        case 'schedule': return route.fulfill({ json: verificationFixture });
        case 'overview':
          if (state === 'failed') return route.fulfill({ status: 503, json: {} });
          if (state === 'empty') return route.fulfill({ json: Object.fromEntries(Object.keys(overviewFixture).map(key => [key, 0])) });
          return route.fulfill({ json: { ...overviewFixture, pending: state === 'pending' } });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture, { waitUntil: 'domcontentloaded', timeout: 90000 });
    const panel = page.getByRole('region', { name: zh ? '备份概览' : 'Backup overview' });
    if (zh) {
      await expect(panel.getByRole('alert')).toBeVisible();
      state = 'empty';
      await panel.getByRole('button', { name: '重试' }).click();
      await expect(panel.getByText('暂无已结束任务')).toBeVisible();
      await expect(panel).not.toContainText('0%');
      state = 'normal';
      await page.evaluate(() => window.dispatchEvent(new Event('online')));
    }
    await expect(panel).toContainText(zh ? '最近一次备份失败' : 'Last backup failed');
    await expect(panel.getByText('9 / 18', { exact: true })).toBeVisible();
    await expect(panel).toContainText((5 / 8).toLocaleString(locale, { style: 'percent', maximumFractionDigits: 1 }));
    await expect(panel.getByText(zh ? /份校验不符/ : /mismatched/).first()).toBeVisible();
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'overview-' + width + '.png'), fullPage: true });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'overview overflow at ' + width);
    const audit = page.getByText(zh ? '操作审计' : 'Activity log', { exact: true });
    await audit.press('Enter');
    const region = page.getByRole('region', { name: zh ? '操作审计' : 'Activity log' });
    if (zh) {
      await expect(page.getByText('审计记录读取失败。')).toBeVisible();
      await page.getByRole('button', { name: '重试', exact: true }).click();
    }
    await expect(region).toContainText('a'.repeat(32));
    await expect(region).toContainText('#17');
    await expect(region).toContainText('3650');
    await expect(region).toContainText('80%');
    await region.scrollIntoViewIfNeeded();
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'audit-' + width + '.png'), fullPage: true });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'audit overflow at ' + width);
    const auditPanel = audit.locator('..');
    await auditPanel.getByRole('button', { name: zh ? '下一页' : 'Next', exact: true }).press('Enter');
    await expect(region).toContainText('b'.repeat(32));
    await expect(region).toContainText(zh ? '自动' : 'Automatic');
    await expect(region).toContainText(zh ? '失败' : 'Failed');
    await expect(region).toBeFocused();
    await auditPanel.getByRole('button', { name: zh ? '上一页' : 'Previous', exact: true }).press('Enter');
    await expect(region).toContainText('a'.repeat(32));
    await auditPanel.getByRole('button', { name: zh ? '导入与恢复' : 'Import and restore' }).click();
    await expect(region).toContainText(zh ? '暂无匹配的审计记录' : 'No matching activity');
    await auditPanel.getByRole('button', { name: zh ? '策略变更' : 'Policy changes' }).click();
    await expect(region).toContainText('3650');
    await expect(region).not.toContainText('a'.repeat(32));
    await auditPanel.getByRole('button', { name: zh ? '下载' : 'Downloads', exact: true }).click();
    await expect(region).toContainText('a'.repeat(32));
    await expect(region).not.toContainText('3650');
    await audit.press('Enter');
    await expect(region).toHaveCount(0);
    const history = page.getByText(zh ? '备份与恢复记录' : 'Backup and restore history', { exact: true });
    for (const [filter, text] of [['failures', zh ? '最近一次备份失败，查看记录' : 'Last backup failed. View records'], ['issues', zh ? '查看异常归档' : 'Review affected archives'], ['failed', zh ? '失败 3 次' : '3 failed'], ['locked', zh ? '已锁定 2 份' : '2 locked']]) {
      await panel.getByText(text, { exact: true }).press('Enter');
      await expect(history).toBeFocused();
      await expect(page.getByText(filter + '-record', { exact: false })).toBeVisible();
      assert.deepEqual(filters.at(-1), [filter, '1']);
    }
    state = 'pending';
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    const pendingLink = panel.getByText(zh ? '最近一次备份状态待确认，查看记录' : 'Last backup status unknown. View records');
    await expect(pendingLink).toBeVisible();
    await expect(panel).not.toContainText(zh ? '最近一次备份失败' : 'Last backup failed');
    if (process.env.CM_TRIAL_SCREENSHOTS) await panel.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'source-alert-' + width + '.png') });
    await pendingLink.press('Enter');
    await expect(history).toBeFocused();
    await expect(page.getByText(/unknown-record/)).toBeVisible();
    assert.deepEqual(filters.at(-1), ['unknown', '1']);
    await page.getByRole('button', { name: zh ? '查看全部记录' : 'Show all records' }).click();
    await expect(page.getByText(zh ? '暂无记录' : 'No records', { exact: true })).toBeVisible();
    assert.deepEqual(filters.at(-1), [null, '1']);
    await page.getByRole('button', { name: zh ? '查看状态待确认的备份' : 'Show backups with unknown status' }).press('Enter');
    await expect(history).toBeFocused();
    await page.getByText(/unknown-record/).click();
    assert.deepEqual(filters.at(-1), ['unknown', '1']);
    const retry = page.getByRole('button', { name: zh ? '按原范围重新备份' : 'Retry with original scope' });
    await expect(retry).toBeEnabled();
    if (process.env.CM_TRIAL_SCREENSHOTS) await history.locator('..').screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'interrupt-source-' + width + '.png') });
    await retry.press('Enter');
    await expect(page.getByText(zh ? '暂无记录' : 'No records', { exact: true })).toBeVisible();
    assert.equal(retries, 1);
    await expect(history).toBeFocused();
    assert.deepEqual(filters.at(-1), [null, '1']);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'filtered overview overflow at ' + width);
    await page.close();
  }
  console.log('Audit pagination and filters, backup overview counts, empty state, retry, reconnect, keyboard and history filters passed');
  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const page = await browser.newPage({ viewport: { width, height: 960 } });
    const zh = locale === 'zh';
    let plan = { ...verificationFixture };
    let offline = zh;
    let running = false;
    const writes = [];
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const request = route.request();
      switch (new URL(request.url()).pathname.split('/').at(-1)) {
        case 'readiness':
          return route.fulfill({ json: { missing: [], environment: { state: 'prepared', profile: {
            side: 'source', source: { lite_site_snapshot_uid: 'snapshot' }, target: {},
          } } } });
        case 'task': return route.fulfill({ json: { task: null } });
        case 'overview': return route.fulfill({ json: overviewFixture });
        case 'history': return route.fulfill({ json: { items: [], more: false } });
        case 'retention': return route.fulfill({ json: storageFixture });
        case 'schedule': return route.fulfill({ json: verificationFixture });
        case 'verification': {
          if (offline) return route.fulfill({ status: 503, json: {} });
          if (request.method() === 'GET') {
            if (running) {
              running = false;
              return route.fulfill({ json: { ...plan, last_status: 'running' } });
            }
            return route.fulfill({ json: plan });
          }
          assert.equal(request.method(), 'PUT');
          const data = request.postDataJSON();
          writes.push(data);
          plan = { ...plan, ...data, revision: 'a'.repeat(32), next_ms: data.enabled ? 1798851600000 : 0 };
          return route.fulfill({ json: plan });
        }
        case 'run':
          assert.equal(request.method(), 'POST');
          assert.deepEqual(request.postDataJSON(), { revision: 'a'.repeat(32), last_ms: 0 });
          plan = { ...plan, last_ms: 1798765200000, last_status: 'issues', verified_count: 2, changed_count: 1, unavailable_count: 1,
            issues: ['changed', 'unavailable'].map((state, i) => ({ id: String(i).repeat(32), state, started_ms: 1798765000000 })) };
          running = true;
          return route.fulfill({ status: 202 });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture, { waitUntil: 'domcontentloaded', timeout: 90000 });
    const check = page.getByRole('region', { name: zh ? '备份校验' : 'Backup integrity' });
    const btn = name => check.getByRole('button', { name, exact: true });
    if (offline) {
      await expect(check.getByRole('alert')).toBeVisible();
      offline = false;
      await btn('重试').click();
    }
    const toggle = btn(zh ? '自动校验' : 'Schedule checks');
    await toggle.click();
    await expect(check.getByRole('combobox')).toBeFocused();
    await check.locator('input[type=time]').fill('03:30');
    await btn(zh ? '启用计划' : 'Enable schedule').click();
    await expect(toggle).toBeFocused();
    assert.deepEqual(writes, [{ time: '03:30', weekday: -1, enabled: true, revision: '' }]);
    await btn(zh ? '立即校验全部' : 'Check all now').click();
    await expect(btn(zh ? '正在校验…' : 'Checking…')).toBeDisabled();
    await expect(check.getByRole('alert')).toContainText(zh ? '归档校验不符' : 'Archive mismatch', { timeout: 12000 });
    await expect(check.getByRole('alert')).toContainText(zh ? '文件无法读取' : 'Files unreadable');
    await expect(check.getByRole('status')).toContainText(zh ? '通过 2 份' : '2 passed');
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'verification overflow at ' + width);
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'check-' + width + '.png'), fullPage: true });
    await toggle.click();
    await btn(zh ? '暂停计划' : 'Pause schedule').click();
    await expect(toggle).toBeFocused();
    assert.equal(writes[1].enabled, false);
    await page.close();
  }
  console.log('Archive verification schedule, immediate run, progress and warnings passed');
  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const page = await browser.newPage({ viewport: { width, height: 940 } });
    const zh = locale === 'zh';
    let policy = { ...storageFixture };
    let offline = zh, empty = true, stale = zh;
    const writes = [];
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const request = route.request();
      switch (new URL(request.url()).pathname.split('/').at(-1)) {
        case 'readiness':
          return route.fulfill({ json: { missing: [], environment: { state: 'prepared', profile: {
            side: 'source', source: { lite_site_snapshot_uid: 'snapshot' }, target: {},
          } } } });
        case 'task': return route.fulfill({ json: { task: null } });
        case 'overview': return route.fulfill({ json: overviewFixture });
        case 'history': return route.fulfill({ json: { items: [], more: false } });
        case 'verification': return route.fulfill({ json: verificationFixture });
        case 'schedule': return route.fulfill({ json: { enabled: false, weekday: -1, time: '02:00', revision: '', next_ms: 0 } });
        case 'retention': {
          if (offline) return route.fulfill({ status: 503, json: {} });
          if (request.method() === 'GET') return route.fulfill({ json: policy });
          assert.equal(request.method(), 'PUT');
          const data = request.postDataJSON();
          assert.equal(data.confirm_deletion, data.automatic);
          writes.push(data);
          policy = { ...policy, ...data, revision: 'b'.repeat(32) };
          return route.fulfill({ json: policy });
        }
        case 'preview': {
          assert.equal(request.method(), 'POST');
          assert.equal(request.postDataJSON().keep_count, 2);
          assert.equal(request.postDataJSON().scope, empty ? 'scheduled' : 'all');
          assert.equal(request.postDataJSON().keep_days, empty ? 0 : 7);
          const items = empty ? [] : [{ backup_coverage: 'partial', scheduled: false, id: 'a'.repeat(32), name: 'long备份名'.repeat(30), bytes: 10240, started_ms: 1798765200000 }];
          return route.fulfill({ json: { token: 'b'.repeat(64), items, count: empty ? 2 : 6, kept_full: 1, kept_partial: 1, unknown_count: empty ? 0 : 1, locked_count: empty ? 0 : 1, recent_count: empty ? 0 : 1, bytes: 10240 * items.length } });
        }
        case 'cleanup':
          assert.deepEqual(request.postDataJSON(), { token: 'b'.repeat(64), confirm_deletion: true });
          if (stale) return route.fulfill({ status: 409, json: { result: 'stale' } });
          writes.push('cleanup');
          return route.fulfill({ json: { removed: 1 } });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture, { waitUntil: 'domcontentloaded', timeout: 90000 });
    const region = page.getByRole('region', { name: zh ? '备份存储' : 'Backup storage' });
    const button = name => region.getByRole('button', { name, exact: true });
    const toggle = button(zh ? '保留策略' : 'Retention policy');
    if (offline) {
      await expect(region.getByRole('alert')).toBeVisible();
      offline = false;
      await button('重试').click();
    }
    await expect(region.getByText(zh ? /预警线。/ : /warning threshold/)).toBeVisible();
    await expect(region.getByText(/3\.0 MiB/)).toBeVisible();
    await toggle.click();
    const keep = region.getByRole('spinbutton').first();
    await expect(keep).toBeFocused();
    await keep.fill('0');
    const preview = button(zh ? '预览清理' : 'Preview cleanup');
    const save = button(zh ? '保存策略' : 'Save policy');
    await expect(save).toBeDisabled();
    await expect(preview).toBeDisabled();
    await keep.fill('2');
    const days = region.getByRole('spinbutton', { name: zh ? /最短保留天数/ : /Minimum days/ });
    await days.fill('3651');
    await expect(preview).toBeDisabled();
    await expect(save).toBeDisabled();
    await days.fill('0');
    await preview.click();
    await expect(region.getByText(zh ? /本次可清理 0 份/ : /Remove 0 to/)).toBeVisible();
    await expect(region.getByRole('radio', { name: zh ? '仅定时备份' : 'Scheduled only' })).toBeChecked();
    await region.getByRole('checkbox').check();
    await region.getByRole('radio', { name: zh ? '仅手动备份' : 'Manual only' }).check();
    await expect(region.getByRole('checkbox')).not.toBeChecked();
    await expect(region.getByText(zh ? /本次可清理 0 份/ : /Remove 0 to/)).toHaveCount(0);
    await region.getByRole('radio', { name: zh ? '全部备份' : 'All backups' }).check();
    await days.fill('7');
    await region.getByRole('checkbox').check();
    await save.click();
    await region.getByRole('dialog').getByRole('button', { name: zh ? '取消' : 'Cancel' }).click();
    await expect(save).toBeFocused();
    assert.equal(writes.length, 0);
    await save.click();
    await region.getByRole('dialog').getByRole('button', { name: zh ? '确认开启' : 'Enable' }).click();
    await expect(region.getByText(zh ? /保留策略已保存/ : /Policy saved/)).toBeVisible();
    assert.equal(writes.length, 1);
    assert.equal(writes[0].scope, 'all');
    assert.equal(writes[0].keep_days, 7);
    empty = false;
    const remove = button(zh ? '清理所列备份' : 'Delete listed backups');
    await preview.click();
    await expect(remove).toBeVisible();
    await expect(region.getByText(zh ? /按份数保留整站备份 1 份、局部备份 1 份/ : /Kept by count: 1 full, 1 partial/)).toBeVisible();
    await expect(region.getByText(zh ? /旧备份范围不明/ : /unknown coverage skipped/)).toBeVisible();
    await expect(region.getByRole('cell', { name: zh ? '局部' : 'Partial', exact: true })).toBeVisible();
    await expect(region.getByText(zh ? /已锁定 1 份/ : /Locked and excluded/)).toBeVisible();
    await expect(region.getByText(zh ? /未满 7 天/ : /Additional backups protected/)).toBeVisible();
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'retention-' + width + '.png'), fullPage: true });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'retention overflow at ' + width);
    const confirmDelete = region.getByRole('dialog').getByRole('button', { name: zh ? '确认删除' : 'Delete', exact: true });
    await remove.click();
    await expect(region.getByRole('dialog')).toContainText(zh ? '手动备份 1 份' : '1 manual');
    await page.keyboard.press('Escape');
    await expect(remove).toBeFocused();
    assert.equal(writes.length, 1);
    if (stale) {
      await remove.click();
      await confirmDelete.click();
      await expect(region.getByText(/归档已变更/)).toBeVisible();
      stale = false;
      await preview.click();
    }
    await remove.click();
    await confirmDelete.click();
    await expect(region.getByText(zh ? /已清理 1 份/ : /Removed 1 backup/)).toBeVisible();
    await expect(toggle).toBeFocused();
    assert.equal(writes[1], 'cleanup');
    await page.close();
  }
  console.log('Archive capacity, retention preview, conflict, confirmations and responsive checks passed');

  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const page = await browser.newPage({ viewport: { width, height: 850 } });
    const zh = locale === 'zh';
    const admin = '/api/v1/admin/system-backup/trial/';
    const run = 'a'.repeat(64);
    const uid = '11111111-2222-4333-8444-555555555555';
    const writes = [];
    let state = 'unregistered';
    let admitted = true;
    let counts = { users: 5, instances: 4 };
    let reads = 0;
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    await page.route('**' + admin + '**', async route => {
      const request = route.request();
      const endpoint = new URL(request.url()).pathname.slice(admin.length);
      const reprepare = { restore_run_id: run, backup_id: 'b'.repeat(32), job_uid: state === 'ready' ? uid : undefined, state, counts };
      if (endpoint === 'readiness' && request.method() === 'GET') {
        reads++;
        return route.fulfill({ json: { runtime_admitted: admitted, reprepare } });
      }
      if (endpoint === 'environment/reprepare' && request.method() === 'POST') {
        writes.push(request.postDataJSON());
        state = 'running';
        if (zh) return route.abort();
        return route.fulfill({ status: 202, json: { reprepare: { ...reprepare, state } } });
      }
      return route.fulfill({ status: 404 });
    });
    await page.goto(origin + fixture, { waitUntil: 'domcontentloaded', timeout: 90000 });
    const check = page.getByRole('button', { name: zh ? '重新检查' : 'Check again' });
    const start = page.getByRole('button', { name: zh ? '归档并重新准备' : 'Archive and prepare again', exact: true });
    await expect(check).toBeVisible({ timeout: 50000 });
    await expect(start).toHaveCount(0);
    const current = page.getByRole('region', { name: zh ? '本轮恢复' : 'Current restore' });
    await expect(current.getByText(zh ? '数据已恢复' : 'Data restored')).toBeVisible();
    await expect(current.getByText(zh ? '5 个用户 · 4 个实例' : '5 users · 4 instances')).toBeVisible();
    const resultsLink = current.getByRole('link', { name: zh ? /查看恢复结果/ : /View restore results/ });
    await expect(resultsLink).toHaveAttribute('href', '/restore-results');
    await expect(resultsLink).toHaveAttribute('target', '_blank');
    await expect(page.getByText(zh ? /当前恢复不受影响/ : /current restore is unaffected/)).toBeVisible();
    const registration = page.getByRole('button', { name: zh ? '下载登记信息' : 'Download registration details' });
    await expect(page.getByRole('button')).toHaveCount(2);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'admitted-' + width + '.png') });
    const next = page.waitForEvent('download');
    await registration.press('Enter');
    const file = await next;
    assert.equal(file.suggestedFilename(), 'readiness.json');
    const chunks = [];
    for await (const chunk of await file.createReadStream()) chunks.push(chunk);
    assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString()), { runtime_admitted: true,
      reprepare: { restore_run_id: run, backup_id: 'b'.repeat(32), state: 'unregistered' } });
    if (zh) {
      admitted = false;
      state = 'ready';
      await check.click();
      await expect(page.getByText(/无法确认任务状态/)).toBeVisible();
      await expect(current).toHaveCount(0);
      await expect(start).toHaveCount(0);
      await expect(registration).toHaveCount(0);
      admitted = true;
      counts = undefined;
    }
    state = 'busy';
    await check.click();
    await expect(page.getByText(/请先停止所有实例|Stop all instances/)).toBeVisible();
    await expect(registration).toHaveCount(0);
    if (zh) await expect(current.getByText(/个用户/)).toHaveCount(0);
    await expect(start).toHaveCount(0);
    state = 'ready';
    await check.click();
    await expect(start).toBeEnabled();
    await start.click();
    await expect(page.getByRole('dialog')).toBeVisible();
    assert.ok(await page.getByRole('dialog').evaluate(el => el.scrollWidth <= el.clientWidth));
    await page.keyboard.press('Escape');
    await expect(start).toBeFocused();
    assert.deepEqual(writes, []);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'archive-' + width + '.png') });
    await start.click();
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'confirm-' + width + '.png') });
    await page.getByRole('button', { name: zh ? '确认归档并重新准备' : 'Confirm archive and preparation' }).click();
    if (zh) {
      await expect(page.getByText(/无法确认任务状态/)).toBeVisible();
      await expect(start).toHaveCount(0);
      await check.click();
    }
    await expect(page.getByText(/正在归档并重新准备|Archiving and preparing/)).toBeVisible();
    await expect(start).toHaveCount(0);
    if (zh) {
      state = 'failed';
      await expect(page.getByText(/归档任务失败/)).toBeVisible({ timeout: 10000 });
      await expect(registration).toBeEnabled();
      assert.ok(reads >= 5);
    }
    assert.deepEqual(writes, [{ restore_run_id: run, job_uid: uid, archive_current: true }]);
    await page.close();
  }
  console.log('Archive preparation checks, confirmation, lost response and status polling passed');

  for (const [locale, width] of [['zh', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const page = await browser.newPage({ viewport: { width, height: 850 } });
    const zh = locale === 'zh';
    let plan = { enabled: false, weekday: -1, time: '02:00', revision: '', next_ms: 0 };
    let conflict = false;
    let offline = zh;
    const writes = [];
    await page.addInitScript(value => localStorage.setItem('clawmanager_locale', value), locale);
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      const request = route.request();
      switch (new URL(request.url()).pathname.split('/').at(-1)) {
        case 'readiness':
          return route.fulfill({ json: { missing: [], environment: { state: 'prepared', profile: {
            side: 'source', deferred_target: true, source: { lite_site_snapshot_uid: 'snapshot', namespace: 'very-long-'.repeat(40) }, target: {},
          } } } });
        case 'task': return route.fulfill({ json: { task: null } });
        case 'overview': return route.fulfill({ json: overviewFixture });
        case 'history': return route.fulfill({ json: { items: [], more: false } });
        case 'retention': return route.fulfill({ json: storageFixture });
        case 'verification': return route.fulfill({ json: verificationFixture });
        case 'schedule':
          if (offline) return route.fulfill({ status: 503, json: {} });
          if (request.method() === 'GET') return route.fulfill({ json: plan });
          assert.equal(request.method(), 'PUT');
          if (conflict) return route.fulfill({ status: 409, json: {} });
          const data = request.postDataJSON();
          writes.push(data);
          plan = { ...data, revision: 'a'.repeat(32), next_ms: data.enabled ? 1798851600000 : 0,
            last_ms: 1798765200000, last_status: 'trial_task_running' };
          return route.fulfill({ json: plan });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture, { waitUntil: 'domcontentloaded', timeout: 90000 });
    const button = name => page.getByRole('button', { name, exact: true });
    const toggle = button(zh ? '定时备份' : 'Schedule backups');
    await expect(page.getByText(zh ? /仅备份 · 恢复时/ : /Backup only ·/)).toBeVisible();
    await expect(page.getByText(zh ? '查看源和目标配置' : 'View source and target configuration')).toHaveCount(0);
    if (offline) {
      await expect(page.getByText('无法读取备份计划')).toBeVisible();
      offline = false;
      await button('重试').click();
    }
    await toggle.click();
    const combo = page.getByRole('combobox', { name: zh ? '执行频率' : 'Frequency' });
    await expect(combo).toBeFocused();
    await combo.press('Enter');
    await page.getByRole('option', { name: zh ? '每周一' : 'Every Monday' }).click();
    const clock = page.locator('input[type=time]');
    await clock.fill('10:25');
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'schedule-' + width + '.png') });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'schedule editor overflow at ' + width);
    await button(zh ? '启用计划' : 'Enable schedule').click();
    await expect(toggle).toBeFocused();
    await expect(page.getByText(zh ? /每周一 10:25/ : /Every Monday 10:25/)).toBeVisible();
    assert.deepEqual(writes, [{ enabled: true, time: '10:25', weekday: 1, revision: '' }]);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'schedule result overflow at ' + width);
    await toggle.click();
    await clock.press('Escape');
    await expect(toggle).toBeFocused();
    await toggle.click();
    if (zh) {
      conflict = true;
      await button('保存计划').click();
      await expect(page.getByText(/计划已被其他人修改/)).toBeVisible();
      conflict = false;
      await button('取消').click();
      await toggle.click();
    }
    await button(zh ? '取消' : 'Cancel').click();
    plan = { ...plan, workspace_unavailable: true, last_static_snapshot: true, last_status: 'succeeded' };
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    await expect(page.getByText(zh ? /无法读取实时工作区/ : /Scheduled backups cannot run/)).toBeVisible();
    await expect(page.getByText(zh ? /使用预制快照/ : /used a registered snapshot/)).toBeVisible();
    await toggle.press('Enter');
    await expect(button(zh ? '保存计划' : 'Save schedule')).toBeDisabled();
    await expect(page.getByText(zh ? /每次从当前工作区/ : /Each run captures/)).toBeVisible();
    await clock.press('Enter');
    assert.equal(writes.length, 1);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'live workspace warning overflow');
    if (process.env.CM_TRIAL_SCREENSHOTS) await toggle.locator('../..').screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'live-' + width + '.png') });
    await button(zh ? '暂停计划' : 'Pause schedule').click();
    await expect(page.getByText(zh ? /已暂停/ : /Paused/)).toBeVisible();
    assert.deepEqual(writes[1], { enabled: false, time: '10:25', weekday: 1, revision: 'a'.repeat(32) });
    await page.close();
  }
  console.log('Backup scheduling, pause, stale edits, keyboard and responsive checks passed');

  for (const deferred of [false, true]) {
    const page = await browser.newPage({ viewport: { width: deferred ? 390 : 1280, height: 840 } });
    await page.addInitScript(() => localStorage.setItem('clawmanager_locale', 'zh'));
    const source = { cluster: 'source', namespace: 'original', artifact_claim: 'export' };
    const target = { cluster: 'recovery', namespace: 'cm-drill-new', artifact_claim: 'import' };
    const id = 'e'.repeat(32);
    const handoff = {
      kind: deferred ? 'clawmanager.trial-restore-handoff.deferred.v1' : 'clawmanager.trial-restore-handoff.v1',
      backup_id: id, ciphertext_sha256: 'f'.repeat(64), source,
      target: deferred ? { cluster: '', namespace: '', artifact_claim: '' } : target,
    };
    let mismatch = true;
    await page.route('**/api/v1/admin/system-backup/trial/**', async route => {
      switch (new URL(route.request().url()).pathname.split('/').at(-1)) {
        case 'imports': return route.fulfill({ json: emptyImports });
        case 'task': return route.fulfill({ json: { task: null } });
        case 'readiness': return route.fulfill({ json: { missing: ['trial_environment_source'], restore_missing: [],
          import_available: true, environment: { state: 'prepared', profile: {
            revision: 'fixture', side: 'target', deferred_target: deferred, source, target,
          } } } });
        case 'import': return route.fulfill({ json: mismatch ? { ...handoff, source: { ...source, namespace: 'other' } } : handoff });
        case 'preflight': return route.fulfill({ json: { backup_id: id, ciphertext_sha256: handoff.ciphertext_sha256,
          readback_verified: true, counts: { users: 4, instances: 3 } } });
        default: return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture);
    const input = page.locator('input[type="file"][accept=".tar,application/x-tar"]');
    const send = () => input.setInputFiles({ name: 'backup.tar', mimeType: 'application/x-tar', buffer: Buffer.from('fixture') });
    const check = page.getByRole('button', { name: '检查此备份', exact: true });
    await send();
    await expect(page.getByText(/交付包无效/)).toBeVisible();
    await expect(check).toBeDisabled();
    mismatch = false;
    await send();
    await expect(page.getByRole('textbox', { name: '备份 ID', exact: true })).toHaveValue(id);
    await check.click();
    await expect(page.getByText(handoff.ciphertext_sha256, { exact: true })).toBeVisible();
    await page.close();
  }
  console.log('Deferred and bound handoffs, wrong source rejection and preflight passed');

  async function open({ locale = 'en', width = 1440, runtime = 'hermes', mode = 'lite', history, backupOptions, teamID, teamIDs, gateway = false, skillHub = false, resources = false, liteSite = false, custom = true, taskError, counts }) {
    const page = await browser.newPage({ viewport: { width, height: 900 } });
    const submissions = [];
    const teamSubmissions = [];
    let fixtureTask = null;
    let lock = { locked_by: 0, lock_revision: '' };
    const instanceName = { hermes: 'Hermes', opencode: 'OpenCode', openclaw: 'OpenClaw', 'deepseek-harness': 'DeepSeek Harness' }[runtime];
    const workspace = { ...source, runtime, relative_root: 'project' };
    const historySource = runtime === 'hermes' ? { hermes_source: source } : { native_source: { ...source, runtime } };
    await page.addInitScript((value) => localStorage.setItem('clawmanager_locale', value), locale);
    await page.route('**/api/v1/admin/system-backup/trial/**', async (route) => {
      const request = route.request();
      const endpoint = new URL(request.url());
      switch (endpoint.pathname.split('/').at(-1)) {
        case 'readiness':
          return route.fulfill({ json: { missing: [], restore_missing: [], environment: { state: 'prepared', profile: {
            side: 'source', revision: 'fixture', source: {
              ...(teamID && { team_backup: { team_id: teamID, user_id: 7 } }),
              ...(teamIDs && { team_backups: teamIDs.map((team_id) => ({ team_id, user_id: 7 })) }),
              ...(gateway && { ai_gateway_backup: true }),
              ...(skillHub && { skill_hub_backup: true }),
              ...(resources && { resources_backup: true }),
              ...(liteSite && { lite_site_snapshot_uid: 'fixture' }),
            }, target: {},
          } } } });
        case 'retention': return route.fulfill({ json: storageFixture });
        case 'verification': return route.fulfill({ json: verificationFixture });
        case 'schedule': return route.fulfill({ json: { enabled: false, weekday: -1, time: '02:00', revision: '', next_ms: 0 } });
        case 'preview':
          assert.equal(request.method(), 'POST');
          assert.equal(request.postDataJSON().mode, 'all');
          return route.fulfill({ json: { lite_site: true, counts, excluded_pro: 3, excluded_pro_ids: [47, 48, 49], totals: { users: 1103, instances: 4205, teams: 2 } } });
        case 'lock': {
          assert.equal(request.method(), 'PUT');
          assert.equal(request.headers()['if-match'], '"' + 'b'.repeat(64) + '"');
          const next = !lock.locked_by;
          assert.deepEqual(request.postDataJSON(), { locked: next, revision: lock.lock_revision });
          lock = { locked_by: next ? 10 : 0, lock_revision: (next ? 'c' : 'd').repeat(32) };
          return route.fulfill({ json: lock });
        }
        case 'overview': return route.fulfill({ json: overviewFixture });
        case 'history':
        case 'verify': {
          const entry = { ...lock, id: 'a'.repeat(32), kind: 'backup', started_ms: 1700000000000, actor_id: 10,
            finished_ms: 1700000000100, ciphertext_sha256: 'b'.repeat(64), archive: 'present', status: 'succeeded', stage: 'done', counts, readback_verified: true };
          return route.fulfill({ json: request.method() === 'POST' ? { ...entry, archive: 'changed' } : { items: [entry], more: false } });
        }
        case 'task':
          return route.fulfill({ json: { task: fixtureTask } });
        case 'backup-options':
          if (backupOptions) return backupOptions(route, endpoint.searchParams);
          return route.fulfill({ json: {
            users: [], instances: [{ id: 42, user_id: 7, name: `${instanceName} fixture`, type: runtime, mode, owner_active_admin: true }],
            ...historySource, workspace_source: workspace,
          } });
        case 'backup-history':
          assert.equal(runtime, 'hermes');
          return history(route, endpoint.searchParams.get('after'));
        case 'opencode':
        case 'openclaw':
        case 'deepseek-harness':
          assert.ok(endpoint.pathname.endsWith(`/backup-native-history/${runtime}`));
          return history(route, endpoint.searchParams.get('after'));
        case 'backup-workspaces':
          return route.fulfill({ json: { ...workspace, relative_dir: 'project', directories: [] } });
        case 'backups':
          assert.equal(request.method(), 'POST');
          if (endpoint.pathname.endsWith('/teams/backups')) {
            teamSubmissions.push(request.postData());
            return route.fulfill({ json: { id: 'fixture-team-job', status: 'succeeded', stage: 'ready', readback_verified: true } });
          }
          submissions.push(request.postDataJSON());
          if (taskError) {
            fixtureTask = { id: 'fixture-job', status: 'failed', stage: 'capture', error: taskError };
            return route.fulfill({ json: fixtureTask });
          }
          fixtureTask = { id: 'fixture-job', status: 'succeeded', stage: 'ready', readback_verified: true, counts };
          return route.fulfill({ json: fixtureTask });
        default:
          return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture, { waitUntil: 'domcontentloaded', timeout: 90000 });
    await page.getByRole('button', { name: locale === 'zh' ? '创建备份' : 'Create backup' }).click();
    if (custom) await page.getByRole('radio', { name: scopeNames[locale][1], exact: true }).check();
    if (custom && !backupOptions) await page.getByRole('checkbox', { name: `${instanceName} fixture`, exact: false }).check();
    return { page, submissions, teamSubmissions, picker: page.getByRole('region', { name: new RegExp(`^${instanceName}`) }) };
  }

  const whole = await open({ liteSite: true, teamIDs: [101, 102], gateway: true, skillHub: true, resources: true,
    custom: false, backupOptions: (route) => route.fulfill({ json: { users: [], instances: [] } }),
    counts: { users: 1103, instances: 4202, teams: 2, skills: 1, llm_models: 1, audit_logs: 10, egress_private_exceptions: 0, skill_blobs: 1 } });
  const wholeScope = whole.page.getByRole('group', { name: 'Backup contents', exact: true });
  const wholeChoice = wholeScope.getByRole('radio', { name: 'All available content', exact: true });
  await expect(wholeChoice).toBeChecked();
  await expect(wholeChoice).toBeFocused();
  await expect(wholeScope.getByText('Includes Skill Hub', { exact: true })).toBeVisible();
  await wholeScope.getByRole('button', { name: 'Preview scope' }).click();
  await expect(wholeScope.getByText('4202 / 4205', { exact: true })).toBeVisible();
  await expect(wholeScope.getByText(/Pro instances excluded.*#47, #48, #49/)).toBeVisible();
  for (const width of [1440, 1280, 768, 390, 320]) {
    await whole.page.setViewportSize({ width, height: 900 });
    assert.ok(await whole.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'scope preview overflow at ' + width);
    if (width === 390 && process.env.CM_TRIAL_SCREENSHOTS) await whole.page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'preview-390.png'), fullPage: true });
  }
  await whole.page.setViewportSize({ width: 1440, height: 900 });
  assert.deepEqual(whole.submissions, []);
  await whole.page.getByText('Backup and restore history', { exact: true }).click();
  await whole.page.getByText(/Files present/).click();
  const remove = whole.page.getByRole('button', { name: 'Delete archive' });
  const lockBackup = whole.page.getByRole('button', { name: 'Lock backup', exact: true });
  const unlockBackup = whole.page.getByRole('button', { name: 'Unlock backup', exact: true });
  await lockBackup.press('Enter');
  await expect(unlockBackup).toBeVisible();
  await expect(remove).toHaveCount(0);
  await expect(whole.page.getByRole('button', { name: 'Download again' })).toBeEnabled();
  await unlockBackup.click();
  await whole.page.keyboard.press('Escape');
  await expect(unlockBackup).toBeFocused();
  await unlockBackup.click();
  await whole.page.getByRole('dialog').getByRole('button', { name: 'Unlock', exact: true }).click();
  await expect(lockBackup).toBeVisible();
  await remove.click();
  await expect(whole.page.getByRole('dialog')).toBeVisible();
  await whole.page.keyboard.press('Escape');
  await expect(remove).toBeFocused();
  await whole.page.route('**/api/v1/admin/system-backup/trial/history/*', route => {
    assert.equal(route.request().method(), 'DELETE');
    return route.fulfill({ status: 409, json: { code: 'another_full_backup_required' } });
  }, { times: 1 });
  await remove.click();
  await whole.page.getByRole('dialog').getByRole('button', { name: 'Delete', exact: true }).click();
  await expect(whole.page.getByText(/No other full backup could be verified/)).toBeVisible();
  await whole.page.getByRole('button', { name: 'Edit name and notes' }).click();
  await whole.page.getByLabel('Notes', { exact: true }).fill('review');
  await whole.page.locator('form:has(textarea)').getByRole('button', { name: 'Cancel', exact: true }).click();
  await whole.page.getByRole('button', { name: 'Verify archive' }).click();
  await expect(whole.page.getByText('Archive mismatch', { exact: false })).toBeVisible();
  await expect(whole.page.getByRole('button', { name: 'Download again' })).toBeDisabled();
  if (process.env.CM_TRIAL_SCREENSHOTS) await whole.page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'scope-and-history.png'), fullPage: true });
  await whole.page.getByText('Backup and restore history', { exact: true }).click();
  await whole.page.route('**/api/v1/admin/system-backup/trial/backups/preview', route =>
    route.fulfill({ json: { blocker: 'unregistered_team', missing_teams: [112] } }), { times: 1 });
  await wholeScope.getByRole('button', { name: 'Preview scope' }).click();
  await expect(wholeScope.getByRole('alert')).toContainText('#112');
  await expect(wholeScope.getByRole('button', { name: 'Create backup' })).toBeDisabled();
  await wholeScope.getByRole('button', { name: 'Preview scope' }).click();
  await expect(wholeScope.getByRole('button', { name: 'Create backup' })).toBeEnabled();
  assert.deepEqual(whole.submissions, []);
  await wholeChoice.focus();
  await whole.page.keyboard.press('Escape');
  await expect(wholeScope).toHaveCount(0);
  const createBackup = whole.page.getByRole('button', { name: 'Create backup', exact: true });
  await expect(createBackup).toBeFocused();
  const downloads = whole.page.getByRole('button', { name: 'Download', exact: true });
  await downloads.focus();
  await whole.page.keyboard.press('Enter');
  await expect(whole.page.getByRole('menuitem', { name: 'Configuration summary', exact: true })).toBeVisible();
  await expect(whole.page.getByRole('menuitem', { name: 'Environment check report', exact: true })).toBeVisible();
  await whole.page.keyboard.press('Escape');
  await expect(downloads).toBeFocused();
  await createBackup.click();
  await wholeScope.getByRole('button', { name: 'Create backup', exact: true }).click();
  await expect.poll(() => whole.submissions).toEqual([{ mode: 'all', team_ids: [101, 102], ai_gateway: true, skill_hub: true, resources: true }]);
  const details = whole.page.getByText('Backup details', { exact: true });
  await details.focus();
  await whole.page.keyboard.press('Enter');
  const technicalDetails = whole.page.getByText('Technical details', { exact: true });
  await expect(whole.page.getByRole('heading', { name: 'Accounts and instances' })).toBeVisible();
  await expect(whole.page.getByRole('definition').filter({ hasText: /^4,202$/ })).toBeVisible();
  await expect(whole.page.getByText('Outbound access exceptions', { exact: true })).toHaveCount(0);
  await expect(whole.page.getByText('skill_blobs', { exact: true })).toBeHidden();
  for (const width of [1440, 1280, 768, 390]) {
    await whole.page.setViewportSize({ width, height: 900 });
    assert.ok(await whole.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    if (process.env.CM_TRIAL_SCREENSHOTS) {
      await whole.page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `backup-details-en-${width}.png`), fullPage: true });
    }
  }
  await technicalDetails.focus();
  await whole.page.keyboard.press('Space');
  await expect(whole.page.getByText('skill_blobs', { exact: true })).toBeVisible();
  await expect(whole.page.getByText('egress_private_exceptions', { exact: true })).toBeVisible();
  await expect(whole.page.getByText('fixture-job', { exact: true })).toBeHidden();
  await whole.page.getByText('Task ID and verification', { exact: true }).click();
  await expect(whole.page.getByText('fixture-job', { exact: true })).toBeVisible();
  await whole.page.close();

  const failedBackup = await open({ locale: 'zh', width: 390, liteSite: true, skillHub: true,
    custom: false, taskError: 'skill_hub_packages', backupOptions: (route) => route.fulfill({ json: { users: [], instances: [] } }) });
  await failedBackup.page.getByRole('button', { name: '创建备份', exact: true }).click();
  await expect(failedBackup.page.getByRole('alert').filter({ hasText: '任务失败' })).toContainText('无法核对源端 Skill Hub 安装包');
  await expect(failedBackup.page.getByRole('button', { name: '下载备份交付包' })).toHaveCount(0);
  await failedBackup.page.close();

  const liteUsers = Array.from({ length: 1050 }, (_, index) => ({
    id: index + 1, name: 'Lite account', active_admin: index === 0,
  }));
  const liteInstances = Array.from({ length: 4100 }, (_, index) => ({
    id: index + 1, user_id: 1 + index % liteUsers.length, name: 'Lite fixture instance',
    mode: 'lite', type: 'hermes', owner_active_admin: index === 0,
  }));
  const liteScope = await open({ liteSite: true, backupOptions: (route, query) => {
    assert.equal(query.get('lite_site'), 'true');
    const afterUser = Number(query.get('after_user'));
    const afterInstance = Number(query.get('after_instance'));
    const users = liteUsers.slice(afterUser, afterUser + 500);
    const instances = liteInstances.slice(afterInstance, afterInstance + 500);
    return route.fulfill({ json: {
      selection_limit: 8192, users, instances,
      next_user_id: afterUser + users.length < liteUsers.length ? users.at(-1).id : undefined,
      next_instance_id: afterInstance + instances.length < liteInstances.length ? instances.at(-1).id : undefined,
    } });
  } });
  await liteScope.page.getByRole('button', { name: 'Select all accounts' }).click();
  await expect(liteScope.page.getByRole('button', { name: 'Clear account selection' })).toBeEnabled({ timeout: 25000 });
  const allLiteInstances = liteScope.page.getByRole('button', { name: 'Select all instances' });
  await allLiteInstances.focus();
  await allLiteInstances.press('Enter');
  await expect(liteScope.page.getByRole('button', { name: 'Clear instance selection' })).toBeFocused({ timeout: 20000 });
  await liteScope.page.getByRole('textbox', { name: 'Filter loaded instances' }).fill('#4100');
  await liteScope.page.getByRole('checkbox', { name: /Lite fixture instance #4100 ·/ }).uncheck();
  await expect(liteScope.page.getByText('Including 1050 accounts and 4099 instances')).toBeVisible();
  await liteScope.page.getByRole('button', { name: 'Create backup' }).click();
  await expect.poll(() => liteScope.submissions).toEqual([{
    mode: 'selected', lite_site: true, user_ids: liteUsers.map(({ id }) => id),
    instances: liteInstances.slice(0, -1).map(({ id, user_id }) => ({ id, user_id })),
  }]);
  await liteScope.page.close();

  const group = sessions(64);
  let releaseInventory;
  const inventoryReady = new Promise((resolve) => { releaseInventory = resolve; });
  const { page, picker, submissions } = await open({ history: async (route) => {
    await inventoryReady;
    return route.fulfill({ json: { ...source, sessions: group } });
  } });
  await expect(page.getByRole('checkbox', { name: /Team #/ })).toHaveCount(0);
  await expect(picker.getByText('Loading sessions…')).toBeVisible();
  if (process.env.CM_TRIAL_SCREENSHOTS) {
    await picker.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'hermes-loading-1440.png') });
  }
  releaseInventory();
  await picker.getByRole('checkbox').first().check();
  const select = picker.getByRole('button', { name: 'Select all' });
  await select.focus();
  await page.keyboard.press('Space');
  const clear = picker.getByRole('button', { name: 'Clear selection' });
  await expect(clear).toBeFocused();
  await expect(picker.getByRole('checkbox', { checked: true })).toHaveCount(64);
  await expect(picker.getByText('64 selected')).toBeVisible();
  await clear.click();
  await expect(picker.getByRole('checkbox', { checked: true })).toHaveCount(0);
  await select.click();
  await picker.getByRole('checkbox').first().uncheck();
  await expect(picker.getByText('63 selected')).toBeVisible();
  await page.getByRole('checkbox', { name: 'Back up this directory and its subdirectories' }).check();
  await select.click();
  await expect(clear).toBeVisible();
  assert.deepEqual(submissions, []);
  await page.getByRole('button', { name: 'Create backup' }).click();
  await expect.poll(() => submissions).toEqual([{
    mode: 'selected', user_ids: [], instances: [{ id: 42, user_id: 7 }],
    hermes_sessions: { ...source, session_ids: group.map(({ id }) => id) },
    workspace_directory: { ...source, relative_dir: 'project' },
  }]);
  await page.close();

  for (const [locale, width] of [['en', 1440], ['zh', 390], ['ja', 768], ['ko', 1280], ['de', 390]]) {
    const zh = locale === 'zh';
    const team = await open({ locale, width, teamID: 101,
      backupOptions: (route) => route.fulfill({ json: {
        users: [{ id: 7, name: 'Trial admin', active_admin: true }],
        instances: [{ id: 42, user_id: 9, name: 'Standalone instance ' + 'LongName'.repeat(18), type: 'hermes', mode: 'lite', owner_active_admin: false }],
      } }),
    });
    const scope = team.page.getByRole('group', { name: zh ? '备份内容' : 'Backup contents', exact: true });
    const teamCheckbox = scope.getByRole('checkbox', { name: /#101$/ });
    const submit = scope.getByRole('button', { name: zh ? '创建备份' : 'Create backup', exact: true });
    await expect(team.page.getByRole('button', { name: /^(备份团队|Back up team)/ })).toHaveCount(0);
    await expect(scope.getByRole('radio')).toHaveCount(2);
    await scope.getByRole('checkbox', { name: /Standalone instance/ }).check();
    await expect(submit).toBeDisabled();
    await teamCheckbox.focus();
    await team.page.keyboard.press('Space');
    await expect(teamCheckbox).toBeChecked();
    await expect(submit).toBeEnabled();
    await scope.getByRole('checkbox', { name: /Trial admin/ }).check();
    assert.deepEqual(team.submissions, []);
    assert.deepEqual(team.teamSubmissions, []);
    assert.ok(await team.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `team backup scope overflow at ${locale}/${width}`);
    if (process.env.CM_TRIAL_SCREENSHOTS) {
      await scope.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `team-backup-${locale}-${width}.png`) });
    }
    await submit.press('Enter');
    await expect.poll(() => team.submissions).toEqual([{
      mode: 'selected', team_id: 101, user_ids: [7], instances: [{ id: 42, user_id: 9 }],
    }]);
    assert.deepEqual(team.teamSubmissions, []);
    await expect(team.page.getByRole('button', { name: zh ? '创建备份' : 'Create backup' })).toBeFocused();
    await team.page.close();
  }

  const emptyOptions = (route) => route.fulfill({ json: { users: [], instances: [] } });
  const all = await open({ teamID: 101, backupOptions: emptyOptions });
  await all.page.getByRole('radio', { name: 'All available content' }).check();
  await expect(all.page.getByText('Includes team #101')).toBeVisible();
  await expect(all.page.getByRole('checkbox', { name: 'Team #101' })).toHaveCount(0);
  await all.page.getByRole('button', { name: 'Create backup', exact: true }).click();
  await expect.poll(() => all.submissions).toEqual([{ mode: 'all', team_id: 101 }]);
  assert.deepEqual(all.teamSubmissions, []);
  await all.page.close();

  const teamOnly = await open({ teamID: 101, backupOptions: emptyOptions });
  await teamOnly.page.getByRole('checkbox', { name: 'Team #101' }).check();
  await teamOnly.page.getByRole('button', { name: 'Create backup', exact: true }).click();
  await expect.poll(() => teamOnly.submissions).toEqual([{ mode: 'selected', team_id: 101, user_ids: [], instances: [] }]);
  assert.deepEqual(teamOnly.teamSubmissions, []);
  await teamOnly.page.close();

  for (const [locale, width, allTeams] of [['en', 1440, false], ['zh', 390, true], ['ja', 768, false], ['ko', 1280, true], ['de', 390, false]]) {
    const teamIDs = [101, 102, 103, 104];
    const { page: teamsPage, submissions: teamSelections } = await open({ locale, width, teamIDs, backupOptions: emptyOptions });
    const zh = locale === 'zh';
    if (allTeams) {
      await teamsPage.getByRole('radio', { name: scopeNames[locale][0], exact: true }).check();
      await expect(teamsPage.getByText(/#104\b/)).toBeVisible();
    } else {
      const first = teamsPage.getByRole('checkbox', { name: /#101$/ });
      await first.focus();
      await teamsPage.keyboard.press('Space');
      await expect(first).toBeChecked();
      await teamsPage.getByRole('checkbox', { name: /#103$/ }).check();
      await expect(teamsPage.getByRole('checkbox', { name: /#102$/ })).not.toBeChecked();
    }
    assert.ok(await teamsPage.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `multi-team scope overflow at ${locale}/${width}`);
    if (process.env.CM_TRIAL_SCREENSHOTS) {
      await teamsPage.getByRole('group', { name: zh ? '备份内容' : 'Backup contents', exact: true })
        .screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `multi-team-${locale}-${width}.png`) });
    }
    await teamsPage.getByRole('button', { name: zh ? '创建备份' : 'Create backup', exact: true }).click();
    await expect.poll(() => teamSelections).toEqual([allTeams
      ? { mode: 'all', team_ids: teamIDs }
      : { mode: 'selected', team_ids: [101, 103], user_ids: [], instances: [] }]);
    await teamsPage.close();
  }

  for (const [locale, width] of [['en', 1440], ['zh', 390], ['ja', 768], ['ko', 1280], ['de', 390]]) {
    const zh = locale === 'zh';
    const fixture = await open({ locale, width, gateway: true, teamID: 101, backupOptions: emptyOptions });
    const { page, submissions } = fixture;
    const scope = page.getByRole('group', { name: zh ? '备份内容' : 'Backup contents', exact: true });
    const gateway = scope.getByRole('checkbox', { name: zh ? 'AI 网关' : 'AI Gateway' });
    const submit = scope.getByRole('button', { name: zh ? '创建备份' : 'Create backup', exact: true });
    await expect(submit).toBeDisabled();
    await gateway.focus();
    await page.keyboard.press('Space');
    await expect(gateway).toBeChecked();
    await expect(submit).toBeEnabled();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `Gateway backup scope overflow at ${locale}/${width}`);
    if (locale === 'zh') {
      await scope.getByRole('checkbox', { name: /#101$/ }).check();
    }
    if (locale === 'en') {
      await scope.getByRole('radio', { name: 'All available content' }).check();
      await expect(scope.getByText('Includes AI Gateway')).toBeVisible();
    }
    if (process.env.CM_TRIAL_SCREENSHOTS) {
      await scope.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `gateway-backup-${locale}-${width}.png`) });
    }
    await submit.press('Enter');
    const expected = locale === 'en' ? { mode: 'all', team_id: 101, ai_gateway: true }
      : { mode: 'selected', ...(zh && { team_id: 101 }), ai_gateway: true, user_ids: [], instances: [] };
    await expect.poll(() => submissions).toEqual([expected]);
    await page.close();
  }

  for (const [locale, width] of [['en', 1440], ['zh', 390], ['ja', 768], ['ko', 1280], ['de', 390]]) {
    const zh = locale === 'zh';
    const { page, submissions } = await open({ locale, width, skillHub: true, gateway: true, teamID: 101, backupOptions: emptyOptions });
    const scope = page.getByRole('group', { name: zh ? '备份内容' : 'Backup contents', exact: true });
    const skillHub = scope.getByRole('checkbox', { name: 'Skill Hub', exact: true });
    const submit = scope.getByRole('button', { name: zh ? '创建备份' : 'Create backup', exact: true });
    await expect(submit).toBeDisabled();
    await skillHub.focus();
    await page.keyboard.press('Space');
    await expect(skillHub).toBeChecked();
    await expect(submit).toBeEnabled();
    if (zh) {
      await scope.getByRole('checkbox', { name: /#101$/ }).check();
      await scope.getByRole('checkbox', { name: 'AI 网关' }).check();
    }
    if (locale === 'en') {
      await scope.getByRole('radio', { name: 'All available content' }).check();
      await expect(scope.getByText('Includes Skill Hub')).toBeVisible();
    }
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `Skill Hub scope overflow at ${locale}/${width}`);
    if (process.env.CM_TRIAL_SCREENSHOTS) {
      await scope.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `skill-hub-backup-${locale}-${width}.png`) });
    }
    await submit.press('Enter');
    const expected = locale === 'en' ? { mode: 'all', team_id: 101, ai_gateway: true, skill_hub: true }
      : { mode: 'selected', ...(zh && { team_id: 101, ai_gateway: true }), skill_hub: true, user_ids: [], instances: [] };
    await expect.poll(() => submissions).toEqual([expected]);
    await page.close();
  }

  for (const [locale, width, label] of [
    ['en', 1440, 'Platform resources'], ['zh', 390, '平台资源管理'],
    ['ja', 768, 'プラットフォームリソース'], ['ko', 1280, '플랫폼 리소스'], ['de', 390, 'Plattformressourcen'],
  ]) {
    const zh = locale === 'zh';
    const { page, submissions } = await open({ locale, width, resources: true, skillHub: true, gateway: true, teamID: 101, backupOptions: emptyOptions });
    const scope = page.getByRole('group', { name: zh ? '备份内容' : 'Backup contents', exact: true });
    const resource = scope.getByRole('checkbox', { name: label, exact: true });
    const submit = scope.getByRole('button', { name: zh ? '创建备份' : 'Create backup', exact: true });
    await expect(submit).toBeDisabled();
    await resource.focus();
    await page.keyboard.press('Space');
    await expect(resource).toBeChecked();
    await expect(submit).toBeEnabled();
    if (zh) {
      await scope.getByRole('checkbox', { name: /#101$/ }).check();
      await scope.getByRole('checkbox', { name: 'Skill Hub' }).check();
    }
    if (locale === 'en') {
      await scope.getByRole('radio', { name: 'All available content' }).check();
      await expect(scope.getByText('Includes platform resources')).toBeVisible();
    }
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `Platform resources scope overflow at ${locale}/${width}`);
    if (process.env.CM_TRIAL_SCREENSHOTS) {
      await scope.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `resources-backup-${locale}-${width}.png`) });
    }
    await submit.press('Enter');
    const expected = locale === 'en' ? { mode: 'all', team_id: 101, ai_gateway: true, skill_hub: true, resources: true }
      : { mode: 'selected', ...(zh && { team_id: 101, skill_hub: true }), resources: true, user_ids: [], instances: [] };
    await expect.poll(() => submissions).toEqual([expected]);
    await page.close();
  }

  let optionAttempts = 0;
  const retryTeam = await open({ teamID: 101, width: 390, backupOptions: (route) =>
    ++optionAttempts === 1 ? route.fulfill({ status: 503, json: {} }) : emptyOptions(route),
  });
  await expect(retryTeam.page.getByRole('alert').filter({ hasText: 'Cannot load available content.' })).toBeVisible();
  await expect(retryTeam.page.getByRole('button', { name: 'Create backup', exact: true })).toBeDisabled();
  await retryTeam.page.getByRole('button', { name: 'Retry', exact: true }).click();
  await expect(retryTeam.page.getByRole('checkbox', { name: 'Team #101' })).toBeVisible();
  await retryTeam.page.close();

  let nativeInventoryRequests = 0;
  const native = await open({ runtime: 'opencode', mode: 'pro', width: 1280, history: (route) => {
    nativeInventoryRequests++;
    return route.fulfill({ json: {
      ...source, runtime: nativeInventoryRequests === 1 ? 'hermes' : 'opencode',
      sessions: [{ id: 'ses_parent', title: 'Native parent' }, { id: 'ses_child', title: 'Native child' }],
    } });
  } });
  await expect(native.picker.getByRole('alert')).toBeVisible();
  await expect(native.picker.getByRole('checkbox')).toHaveCount(0);
  if (process.env.CM_TRIAL_SCREENSHOTS) {
    await native.picker.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'opencode-error-1280.png') });
  }
  await native.picker.getByRole('button', { name: 'Retry session list' }).click();
  await native.picker.getByRole('button', { name: 'Select all' }).click();
  await native.page.getByRole('checkbox', { name: 'Back up this directory and its subdirectories' }).check();
  if (process.env.CM_TRIAL_SCREENSHOTS) {
    await native.page.getByRole('group', { name: 'Backup contents' }).screenshot({
      path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'opencode-1280.png'),
    });
  }
  await native.page.getByRole('button', { name: 'Create backup' }).click();
  await expect.poll(() => native.submissions).toEqual([{
    mode: 'selected', user_ids: [], instances: [{ id: 42, user_id: 7 }],
    native_sessions: { ...source, runtime: 'opencode', session_ids: ['ses_parent', 'ses_child'] },
    workspace_directory: { ...source, relative_dir: 'project' },
  }]);
  await native.page.close();

  const openClaw = await open({ runtime: 'openclaw', width: 768, history: (route) => route.fulfill({ json: {
    ...source, runtime: 'openclaw', sessions: [{ id: 'main:original', title: '主会话' }, { id: 'work:original', title: '工作会话' }],
  } }) });
  await openClaw.picker.getByRole('button', { name: 'Select all' }).click();
  await openClaw.page.getByRole('checkbox', { name: 'Back up this directory and its subdirectories' }).check();
  if (process.env.CM_TRIAL_SCREENSHOTS) {
    await openClaw.page.getByRole('group', { name: 'Backup contents' }).screenshot({
      path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'openclaw-768.png'),
    });
  }
  await openClaw.page.getByRole('button', { name: 'Create backup' }).click();
  await expect.poll(() => openClaw.submissions).toEqual([{
    mode: 'selected', user_ids: [], instances: [{ id: 42, user_id: 7 }],
    native_sessions: { ...source, runtime: 'openclaw', session_ids: ['main:original', 'work:original'] },
    workspace_directory: { ...source, relative_dir: 'project' },
  }]);
  await openClaw.page.close();

  const deepSeekIDs = ['session-abc', 'session-' + 'long'.repeat(28)];
  const deepSeek = await open({ runtime: 'deepseek-harness', mode: 'pro', width: 390, history: (route) => route.fulfill({ json: {
    ...source, runtime: 'deepseek-harness', sessions: deepSeekIDs.map((id) => ({ id, title: '' })),
  } }) });
  await expect(deepSeek.picker.getByText('Related sessions needed for restore are included.')).toBeVisible();
  const longSession = deepSeek.picker.getByRole('checkbox', { name: deepSeekIDs[1], exact: true });
  await expect(longSession).toBeVisible();
  await longSession.focus();
  const fullName = deepSeek.page.getByText(deepSeekIDs[1], { exact: true });
  await expect(fullName).toHaveCount(2);
  await expect(fullName.last()).toBeVisible();
  assert.ok(await deepSeek.picker.getByText(deepSeekIDs[1], { exact: true }).evaluate(
    (name) => name.scrollWidth > name.clientWidth && getComputedStyle(name).whiteSpace === 'nowrap',
  ));
  await deepSeek.page.keyboard.press('Escape');
  await expect(longSession).toBeFocused();
  await deepSeek.picker.getByRole('button', { name: 'Select all' }).click();
  await expect(deepSeek.picker.getByRole('checkbox', { checked: true })).toHaveCount(2);
  await deepSeek.page.getByRole('checkbox', { name: 'Back up this directory and its subdirectories' }).check();
  assert.ok(await deepSeek.page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
  if (process.env.CM_TRIAL_SCREENSHOTS) {
    await deepSeek.picker.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, 'deepseek-harness-390.png') });
  }
  await deepSeek.page.getByRole('button', { name: 'Create backup' }).click();
  await expect.poll(() => deepSeek.submissions).toEqual([{
    mode: 'selected', user_ids: [], instances: [{ id: 42, user_id: 7 }],
    native_sessions: { ...source, runtime: 'deepseek-harness', session_ids: deepSeekIDs },
    workspace_directory: { ...source, relative_dir: 'project' },
  }]);
  await deepSeek.page.close();

  let firstRequest = true;
  const large = await open({ width: 390, history: (route, after) => {
    if (firstRequest) {
      firstRequest = false;
      return route.fulfill({ status: 503, json: {} });
    }
    return route.fulfill({ json: { ...source, ...(after
      ? { sessions: sessions(1, 101) }
      : { sessions: sessions(100), next: 'session-100' }) } });
  } });
  await expect(large.picker.getByRole('alert')).toBeVisible();
  await large.picker.getByRole('button', { name: 'Retry session list' }).click();
  await expect(large.picker.getByRole('button', { name: 'Select all' })).toBeDisabled();
  await expect(large.picker.getByText(/64 sessions manually/)).toBeVisible();
  await large.picker.getByRole('checkbox').first().check();
  await large.picker.getByRole('button', { name: 'More sessions' }).click();
  await expect(large.picker.getByRole('checkbox')).toHaveCount(101);
  await expect(large.picker.getByRole('checkbox').first()).toBeChecked();
  await large.page.close();

  const userList = [
    { id: 7, name: 'Active admin', active_admin: true },
    { id: 8, name: 'Guest', active_admin: false },
  ];
  const instanceList = [
    { id: 42, user_id: 7, name: 'Fixture one', type: 'hermes', mode: 'lite', owner_active_admin: true },
    { id: 43, user_id: 8, name: 'Fixture two', type: 'opencode', mode: 'pro', owner_active_admin: false },
  ];
  const requests = [];
  let failedPage = true;
  const bulk = await open({ backupOptions: (route, query) => {
    requests.push(query.toString());
    if (query.has('after_user')) {
      if (failedPage) {
        failedPage = false;
        return route.fulfill({ status: 503, json: {} });
      }
      return route.fulfill({ json: { users: userList.slice(1), instances: [] } });
    }
    if (query.has('after_instance')) return route.fulfill({ json: { users: [], instances: instanceList.slice(1) } });
    return route.fulfill({ json: { users: userList.slice(0, 1), instances: instanceList.slice(0, 1), next_user_id: 7, next_instance_id: 42 } });
  } });
  const accounts = bulk.page.getByRole('button', { name: 'Select all accounts' });
  await bulk.page.getByRole('checkbox', { name: /Active admin/ }).check();
  await accounts.focus();
  await bulk.page.keyboard.press('Space');
  await expect(bulk.page.getByText('Cannot load available content.', { exact: true })).toBeVisible();
  await expect(bulk.page.getByRole('checkbox', { name: /Active admin/ })).toBeChecked();
  await expect(accounts).toBeFocused();
  await bulk.page.keyboard.press('Enter');
  const clearAccounts = bulk.page.getByRole('button', { name: 'Clear account selection' });
  await expect(clearAccounts).toBeFocused();
  await expect(bulk.page.getByRole('checkbox', { name: /Guest/ })).toBeChecked();
  await bulk.page.getByRole('button', { name: 'Select all instances' }).click();
  await expect(bulk.page.getByRole('checkbox', { name: /Fixture two/ })).toBeChecked();
  await clearAccounts.click();
  await expect(bulk.page.getByText('Including 2 accounts and 2 instances')).toBeVisible();
  await bulk.page.getByRole('checkbox', { name: /Fixture two/ }).uncheck();
  await bulk.page.getByRole('button', { name: 'Create backup' }).click();
  await expect.poll(() => bulk.submissions).toEqual([{
    mode: 'selected', user_ids: [], instances: [{ id: 42, user_id: 7 }],
  }]);
  assert.deepEqual(requests, ['', 'after_user=7', 'after_user=7', 'after_instance=42']);
  await bulk.page.close();

  const bounded = await open({ width: 390, backupOptions: (route, query) => {
    const users = Array.from({ length: 100 }, (_, index) => ({ ...userList[0], id: Number(query.get('after_user')) + index + 1 }));
    return route.fulfill({ json: { users, instances: [], next_user_id: users.at(-1).id } });
  } });
  await bounded.page.getByRole('checkbox', { name: /Active admin #1 ·/ }).check();
  await bounded.page.getByRole('button', { name: 'Select all accounts' }).click();
  await expect(bounded.page.getByRole('alert')).toContainText('exceeds 256 items');
  await expect(bounded.page.getByRole('checkbox', { checked: true })).toHaveCount(1);
  await expect(bounded.page.getByRole('button', { name: 'Select all instances' })).toHaveCount(0);
  await bounded.page.close();

  for (const [locale, width, label, count, selectInstances] of [
    ['zh', 1440, '全选', 1, '全选实例'], ['en', 1280, 'Select all', 0, 'Select all instances'],
    ['ja', 768, 'すべて選択', 65, 'インスタンスをすべて選択'],
    ['ko', 390, '모두 선택', 1, '모든 인스턴스 선택'], ['de', 390, 'Alle auswählen', 1, 'Alle Instanzen auswählen'],
  ]) {
    const example = await open({ locale, width, history: (route) => route.fulfill({ json: { ...source, sessions: sessions(count) } }) });
    await expect(example.page.getByRole('button', { name: selectInstances, exact: true })).toHaveCount(0);
    const button = example.picker.getByRole('button', { name: label, exact: true });
    if (count === 0) {
      await expect(example.picker.getByText('This instance has no sessions to back up.')).toBeVisible();
      await expect(button).toHaveCount(0);
    } else {
      await expect(button).toBeVisible();
      if (count > 64) await expect(button).toBeDisabled();
      if (width < 768) await expect(button).toHaveCSS('min-height', '44px');
      assert.ok(await example.page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
    }
    if (process.env.CM_TRIAL_SCREENSHOTS) {
      await example.picker.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `${locale}-${width}.png`) });
    }
    await example.page.getByRole('checkbox', { name: /fixture #42/ }).uncheck();
    const selectInstancesButton = example.page.getByRole('button', { name: selectInstances, exact: true });
    await expect(selectInstancesButton).toBeVisible();
    if (width < 768) await expect(selectInstancesButton).toHaveCSS('min-height', '44px');
    assert.ok(await example.page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
    await example.page.close();
  }
  const preflightID = '5'.repeat(32);
  for (const [locale, width] of [['zh-CN', 1440], ['en', 1280], ['ja', 768], ['ko', 390], ['de', 320]]) {
    const page = await browser.newPage({ viewport: { width, height: 900 }, reducedMotion: 'reduce' });
    const zh = locale === 'zh-CN';
    await page.addInitScript((language) => localStorage.setItem('clawmanager_locale', language), locale);
    const instanceName = `Hermes ${'长いインスタンス名'.repeat(18)}`;
    let failInspection = false;
    await page.route('**/api/v1/admin/system-backup/trial/**', async (route) => {
      const endpoint = new URL(route.request().url()).pathname.split('/').at(-1);
      if (endpoint === 'task') return route.fulfill({ json: { task: null } });
      if (endpoint === 'readiness') return route.fulfill({ json: {
        missing: [], restore_missing: [], environment: { state: 'prepared', profile: { side: 'target', revision: 'fixture', source: {}, target: {} } },
      } });
      if (endpoint === 'imports') return route.fulfill({ json: emptyImports });
      if (endpoint === 'preflight') {
        if (failInspection) return route.fulfill({ status: 503, json: {} });
        return route.fulfill({ json: {
          comparison: { format: 'v1', target_rows: { users: 2 }, source_image: 'a'.repeat(64), target_image: 'b'.repeat(64) },
          backup_id: preflightID, readback_verified: true, ciphertext_sha256: 'b'.repeat(64),
          instance_starts: [
            { instance_id: 7402, name: instanceName, runtime: 'hermes', mode: 'pro', checks: [{ code: 'pro_lite_image', status: 'attention' }] },
            { instance_id: 7405, name: 'OpenCode Lite', runtime: 'opencode', mode: 'lite', checks: [{ code: 'pool_unverified', status: 'verify' }] },
          ],
        } });
      }
      return route.fulfill({ status: 404, json: {} });
    });
    await page.goto(origin + fixture);
    const input = page.getByRole('textbox', { name: zh ? '备份 ID' : 'Backup ID', exact: true });
    const check = page.getByRole('button', { name: zh ? '检查此备份' : 'Check this backup', exact: true });
    const results = page.getByRole('region', { name: zh ? '实例启动前置检查' : 'Instance startup checks' });
    await expect(results).toHaveCount(0);
    await input.fill(preflightID);
    await check.click();
    await expect(page.getByRole('region', { name: zh ? '恢复差异' : 'Restore comparison' })).toBeVisible();
    await expect(results.getByText(zh ? '需处理' : 'Action needed', { exact: true })).toBeVisible();
    if (width >= 768) await expect(results.getByText(zh ? 'Pro 镜像指向 Lite' : 'Pro uses a Lite image', { exact: true })).toBeVisible();
    await expect(results.getByText(zh ? '待核对' : 'Needs verification', { exact: true })).toBeVisible();
    await expect(page.getByRole('button', { name: zh ? '恢复到隔离环境' : 'Restore to isolated target', exact: true })).toBeEnabled();
    const details = results.getByRole('button', { name: /#7402(?: 的启动检查)?$/ });
    await details.focus();
    await page.keyboard.press('Enter');
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByText(zh ? /核对源实例的 Pro 镜像登记/ : /Correct the source Pro image registration/)).toBeVisible();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `restore startup dialog overflow at ${locale}/${width}`);
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `startup-details-${locale}-${width}.png`) });
    await page.keyboard.press('Escape');
    await expect(details).toBeFocused();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `restore startup table overflow at ${locale}/${width}`);
    if (process.env.CM_TRIAL_SCREENSHOTS) await page.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `startup-checks-${locale}-${width}.png`) });
    if (zh) {
      const summary = results.getByRole('group', { name: '检查汇总' });
      await expect(summary.getByText('需处理 1')).toBeVisible();
      await expect(summary.getByText('待核对 1')).toBeVisible();
      const reason = results.getByRole('combobox', { name: '检查项' });
      await reason.click();
      await page.getByRole('option', { name: 'Pro 镜像指向 Lite (1)' }).click();
      await expect(details).toBeVisible();
      await expect(results.getByText('OpenCode Lite')).toHaveCount(0);
      const runtime = results.getByRole('combobox', { name: '运行类型' });
      await runtime.click();
      await page.getByRole('option', { name: 'OpenCode (1)' }).click();
      await expect(details).toHaveCount(0);
      await expect(results.getByText('OpenCode Lite')).toBeVisible();
      await expect(reason).toHaveText('全部检查结果 (1)');
    }
    failInspection = true;
    await check.click();
    await expect(results).toHaveCount(0);
    await expect(check).toBeEnabled();
    await page.close();
  }

  const activationPage = await browser.newPage({ viewport: { width: 390, height: 900 } });
  await activationPage.addInitScript(() => {
    localStorage.setItem('clawmanager_locale', 'en');
    if (location.pathname !== '/login') {
      localStorage.setItem('access_token', 'restore-management-session');
      localStorage.setItem('refresh_token', 'restore-management-refresh');
    }
  });
  const backupID = '1'.repeat(32);
  const digest = '2'.repeat(64);
  const targetNamespace = 'cm-drill-activation';
  const completedRestore = { id: '3'.repeat(32), backup_id: backupID, status: 'succeeded',
    stage: 'done', readback_verified: true, ciphertext_sha256: digest };
  let restore;
  let checked = false;
  let sentProof;
  let proofChecks = 0;
  await activationPage.route('**/api/v1/**', async (route) => {
    const request = route.request();
    const endpoint = new URL(request.url()).pathname.split('/').at(-1);
    switch (endpoint) {
      case 'imports': return route.fulfill({ json: emptyImports });
      case 'readiness':
        return route.fulfill({ json: {
          missing: ['trial_environment_source'], restore_missing: [],
          environment: { state: 'prepared', profile: { side: 'target', revision: 'fixture', source: {}, target: {
            namespace: targetNamespace, runtime_activation: { deployment: 'manager', uid: 'fixture', container: 'app' },
          } } },
        } });
      case 'task':
        return route.fulfill({ json: { task: restore ?? null } });
      case 'preflight':
        assert.match(request.url(), new RegExp('/' + backupID + '/preflight$'));
        checked = true;
        return route.fulfill({ json: { backup_id: backupID, readback_verified: true, ciphertext_sha256: digest } });
      case 'restore':
        assert.equal(checked, true);
        assert.equal(new URL(request.url()).searchParams.get('expected_ciphertext_sha256'), digest);
        restore = { ...completedRestore, status: 'running', readback_verified: false };
        return route.fulfill({ status: 202, json: restore });
      case 'activate-runtime': {
        assert.match(request.url(), new RegExp('/' + backupID + '/activate-runtime$'));
        const body = request.postDataJSON();
        assert.equal(body.ciphertext_sha256, digest);
        assert.match(body.proof, /^[0-9a-f]{64}$/);
        sentProof = body.proof;
        return route.fulfill({ status: 202, json: {} });
      }
      case 'activation':
        if (!sentProof) return route.fulfill({ status: 404, json: {} });
        assert.equal(request.headers()['x-trial-activation-proof'], sentProof);
        proofChecks += 1;
        if (proofChecks === 1) return route.fulfill({ status: 503, json: {} });
        return route.fulfill({ json: { backup_id: proofChecks === 2 ? '4'.repeat(32) : backupID, namespace: targetNamespace } });
      default:
        return route.fulfill({ status: 404, json: {} });
    }
  });
  await activationPage.route('**/login?restored=1', (route) => route.fulfill({ contentType: 'text/html', body: '<title>Login</title>' }));
  await activationPage.goto(origin + fixture);
  await activationPage.getByRole('textbox', { name: 'Backup ID', exact: true }).fill(backupID);
  const restoreButton = activationPage.getByRole('button', { name: 'Restore and enable isolated runtime', exact: true });
  await expect(restoreButton).toBeDisabled();
  await activationPage.getByRole('button', { name: 'Check this backup', exact: true }).click();
  await expect(restoreButton).toBeEnabled();
  await restoreButton.focus();
  await activationPage.keyboard.press('Enter');
  await expect(activationPage.getByRole('status').filter({ hasText: 'Restore task' }).getByText('Running', { exact: true })).toBeVisible();
  const activation = activationPage.getByRole('button', { name: 'Enable isolated runtime', exact: true });
  await expect(activation).toHaveCount(0);
  restore = completedRestore;
  await expect.poll(() => proofChecks, { timeout: 15_000 }).toBe(3);
  await expect(activationPage).toHaveURL(origin + '/login?restored=1');
  assert.deepEqual(await activationPage.evaluate(() => [
    localStorage.getItem('access_token'), localStorage.getItem('refresh_token'),
  ]), [null, null]);
  await activationPage.close();

  for (const [width, locale] of [[1440, 'zh'], [1280, 'en'], [768, 'de'], [390, 'zh'], [390, 'ja'], [390, 'ko']]) {
    const resetPage = await browser.newPage({ viewport: { width, height: 900 } });
    const chinese = locale === 'zh';
    const backupInput = resetPage.getByRole('textbox', { name: chinese ? '备份 ID' : 'Backup ID', exact: true });
    const resetButton = resetPage.getByRole('button', { name: chinese ? '清空隔离恢复数据' : 'Clear isolated restore data', exact: true });
    const confirmation = resetPage.getByRole('dialog');
    let task = width === 1440 ? { ...completedRestore, counts: { users: 1103, instances: 4202 } }
      : { ...completedRestore, status: 'failed', stage: 'restore', error: 'restore_target_conflict' };
    let pendingReset = false;
    let calls = 0;
    let pendingReadiness;
    const nextBackupID = 'a'.repeat(32);
    const nextDigest = 'b'.repeat(64);
    const sourcePlacement = { cluster: 'source', namespace: 'cm-drill-source', artifact_claim: 'backup-export' };
    const targetPlacement = { cluster: 'target', namespace: targetNamespace, artifact_claim: 'backup-import' };
    await resetPage.addInitScript((value) => localStorage.setItem('clawmanager_locale', value), locale);
    await resetPage.route('**/api/v1/admin/system-backup/trial/**', async (route) => {
      switch (new URL(route.request().url()).pathname.split('/').at(-1)) {
        case 'imports': return route.fulfill({ json: emptyImports });
        case 'readiness':
          await pendingReadiness;
          return route.fulfill({ json: { missing: ['trial_environment_source'], restore_missing: [], reset_pending: pendingReset,
            import_available: true, environment: {
              state: 'prepared', profile: { side: 'target', revision: 'fixture',
                source: { ...sourcePlacement, lite_site_snapshot_uid: 'fixture' },
                target: { ...targetPlacement, runtime_activation: { deployment: 'manager', uid: 'fixture', container: 'app' } } },
          } } });
        case 'task':
          return route.fulfill({ json: { task } });
        case 'import':
          return route.fulfill({ json: { kind: 'clawmanager.trial-restore-handoff.v1', backup_id: nextBackupID,
            ciphertext_sha256: nextDigest, source: sourcePlacement, target: targetPlacement } });
        case 'preflight':
          if (new URL(route.request().url()).pathname.split('/').at(-2) === backupID) {
            return route.fulfill({ status: 503, json: {} });
          }
          assert.equal(new URL(route.request().url()).pathname.split('/').at(-2), nextBackupID);
          return route.fulfill({ json: { backup_id: nextBackupID, readback_verified: true,
            ciphertext_sha256: nextDigest, counts: { users: 4, instances: 3 } } });
        case 'reset-restore':
          assert.deepEqual(route.request().postDataJSON(), { revision: 'fixture' });
          calls += 1;
          task = { id: String(4 + calls).repeat(32), operation: 'reset_restore', status: 'running', stage: 'reset_restore' };
          return route.fulfill({ status: 202, json: task });
        default:
          return route.fulfill({ status: 404, json: {} });
      }
    });
    await resetPage.goto(origin + fixture);
    await backupInput.fill(backupID);
    if (width === 1440) {
      const enable = resetPage.getByRole('button', { name: '启用隔离运行入口', exact: true });
      await expect(enable).toBeVisible();
      await expect(resetPage.getByText('数据已恢复', { exact: true })).toBeVisible();
      const requestError = resetPage.getByText('未能获取预检结果。请检查环境就绪状态，再点击“检查此备份”。', { exact: true });
      await resetPage.getByRole('button', { name: '检查此备份', exact: true }).click();
      await expect(requestError).toBeVisible();
      await backupInput.fill(nextBackupID);
      await expect(enable).toHaveCount(0);
      await expect(resetPage.getByText(completedRestore.id, { exact: true })).toHaveCount(0);
      await expect(requestError).toHaveCount(0);
      const { promise, resolve } = Promise.withResolvers();
      pendingReadiness = promise;
      await resetPage.getByRole('button', { name: '检查环境就绪状态', exact: true }).click();
      try {
        await expect(resetPage.getByText('正在检查当前环境…', { exact: true })).toBeVisible();
        await expect(resetPage.getByRole('button', { name: '创建备份', exact: true })).toHaveCount(0);
        await expect(resetPage.getByText(completedRestore.id, { exact: true })).toHaveCount(0);
      } finally {
        resolve();
      }
      await expect(resetButton).toBeEnabled();
      await backupInput.fill(backupID);
      await expect(enable).toBeVisible();
    }
    await resetButton.focus();
    await resetPage.keyboard.press('Enter');
    await expect(confirmation.getByRole('button', { name: chinese ? '取消' : 'Cancel' })).toBeFocused();
    assert.ok(await confirmation.evaluate((dialog) => dialog.getBoundingClientRect().width <= window.innerWidth));
    await resetPage.keyboard.press('Escape');
    await expect(resetButton).toBeFocused();
    assert.equal(calls, 0);
    await expect(backupInput).toHaveValue(backupID);
    await resetButton.click();
    await confirmation.getByRole('button', { name: chinese ? '清空恢复数据' : 'Clear restored data', exact: true }).click();
    await expect(resetPage.getByRole('button', { name: chinese ? '正在清空恢复数据…' : 'Clearing restored data…' })).toBeDisabled();
    await expect(backupInput).toHaveValue(backupID);
    if (width === 1440) {
      pendingReset = true;
      task = { ...task, status: 'failed', error: 'workspace_files' };
      const resume = resetPage.getByRole('button', { name: '继续清空恢复数据', exact: true });
      await expect(resume).toBeEnabled();
      await expect(resetPage.getByRole('button', { name: '检查此备份', exact: true })).toBeDisabled();
      await expect(resetPage.getByRole('button', { name: '恢复并启用隔离运行', exact: true })).toBeDisabled();
      await expect(backupInput).toHaveValue(backupID);
      await resume.click();
      await confirmation.getByRole('button', { name: '清空恢复数据', exact: true }).click();
      await expect(resetPage.getByRole('button', { name: '正在清空恢复数据…' })).toBeDisabled();
      pendingReset = false;
    }
    task = { ...task, status: 'succeeded', stage: 'done' };
    await expect(backupInput).toHaveValue('');
    const resetNotice = resetPage.getByText(chinese ? '隔离恢复数据已清空，可以选择备份重新恢复。' : 'Isolated restore data cleared. Select a backup to restore.');
    const resetTaskReceipt = resetPage.getByText(task.id, { exact: true });
    await expect(resetNotice).toBeVisible();
    await expect(resetTaskReceipt).toHaveCount(0);
    const deliveryInput = resetPage.locator('input[type="file"][accept=".tar,application/x-tar"]');
    await deliveryInput.setInputFiles({ name: 'new-backup.tar', mimeType: 'application/x-tar', buffer: Buffer.from('fixture') });
    await expect(backupInput).toHaveValue(nextBackupID);
    await expect(resetNotice).toHaveCount(0);
    const importNotice = resetPage.getByText(chinese ? '原件已到目标导入卷，请检查此备份。' :
      'The original files are on the target import volume. Run the backup check.', { exact: true });
    await expect(importNotice).toBeVisible();
    await resetPage.getByRole('button', { name: chinese ? '检查此备份' : 'Check this backup', exact: true }).click();
    await expect(resetPage.getByText(nextDigest, { exact: true })).toBeVisible();
    await expect(resetPage.getByText(chinese ? '4 个用户 · 3 个实例' : '4 users · 3 instances', { exact: true })).toBeVisible();
    await expect(importNotice).toHaveCount(0);
    await expect(resetTaskReceipt).toHaveCount(0);
    await expect(resetNotice).toHaveCount(0);
    assert.ok(await resetPage.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
    if (process.env.CM_TRIAL_SCREENSHOTS) {
      await resetPage.screenshot({ path: path.join(process.env.CM_TRIAL_SCREENSHOTS, `reset-reimport-${locale}-${width}.png`) });
    }
    assert.equal(calls, width === 1440 ? 2 : 1);
    await resetPage.close();
  }
  console.log('Trial backup selection, workspace payload, keyboard, locale layouts, isolated runtime activation, and trial reset passed');
} finally {
  try { await browser?.close(); } finally { await server.close(); }
}
