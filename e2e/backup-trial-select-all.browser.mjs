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
        createRoot(document.getElementById('root')).render(
          React.createElement(FluentProvider, { theme: webLightTheme },
            React.createElement(I18nProvider, null, React.createElement(TrialBackupPanel))));`;
    },
    configureServer(vite) {
      vite.middlewares.use(async (req, res, next) => {
        if (req.url !== fixture) return next();
        res.setHeader('Content-Type', 'text/html');
        res.end(await vite.transformIndexHtml(fixture, `<!DOCTYPE html><meta name="viewport" content="width=device-width, initial-scale=1"><div id="root"></div><script type="module" src="${fixture}.js"></script>`));
      });
    },
  }],
});

const source = { user_id: 7, instance_id: 42 };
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

  async function open({ locale = 'en', width = 1440, runtime = 'hermes', mode = 'lite', history, backupOptions }) {
    const page = await browser.newPage({ viewport: { width, height: 900 } });
    const submissions = [];
    const instanceName = { hermes: 'Hermes', opencode: 'OpenCode', openclaw: 'OpenClaw', 'deepseek-harness': 'DeepSeek Harness' }[runtime];
    const workspace = { ...source, runtime, relative_root: 'project' };
    const historySource = runtime === 'hermes' ? { hermes_source: source } : { native_source: { ...source, runtime } };
    await page.addInitScript((value) => localStorage.setItem('clawmanager_locale', value), locale);
    await page.route('**/api/v1/admin/system-backup/trial/**', async (route) => {
      const request = route.request();
      const endpoint = new URL(request.url());
      switch (endpoint.pathname.split('/').at(-1)) {
        case 'readiness':
          return route.fulfill({ json: { missing: [], restore_missing: [], environment: { state: 'prepared', profile: { side: 'source', revision: 'fixture', source: {}, target: {} } } } });
        case 'task':
          return route.fulfill({ json: { task: null } });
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
          submissions.push(request.postDataJSON());
          return route.fulfill({ json: { id: 'fixture-job', status: 'succeeded', stage: 'ready', readback_verified: true } });
        default:
          return route.fulfill({ status: 404, json: {} });
      }
    });
    await page.goto(origin + fixture, { waitUntil: 'domcontentloaded', timeout: 90000 });
    await page.getByRole('button', { name: locale === 'zh' ? '选择备份内容' : 'Choose backup contents' }).click();
    if (!backupOptions) await page.getByRole('checkbox', { name: `${instanceName} fixture`, exact: false }).check();
    return { page, submissions, picker: page.getByRole('region', { name: new RegExp(`^${instanceName}`) }) };
  }

  const group = sessions(64);
  let releaseInventory;
  const inventoryReady = new Promise((resolve) => { releaseInventory = resolve; });
  const { page, picker, submissions } = await open({ history: async (route) => {
    await inventoryReady;
    return route.fulfill({ json: { ...source, sessions: group } });
  } });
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
  await page.getByRole('button', { name: 'Create selected backup' }).click();
  await expect.poll(() => submissions).toEqual([{
    mode: 'selected', user_ids: [], instances: [{ id: 42, user_id: 7 }],
    hermes_sessions: { ...source, session_ids: group.map(({ id }) => id) },
    workspace_directory: { ...source, relative_dir: 'project' },
  }]);
  await page.close();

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
  await native.page.getByRole('button', { name: 'Create selected backup' }).click();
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
  await openClaw.page.getByRole('button', { name: 'Create selected backup' }).click();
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
  await deepSeek.page.getByRole('button', { name: 'Create selected backup' }).click();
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
  await bulk.page.getByRole('button', { name: 'Create selected backup' }).click();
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
      if (endpoint === 'preflight') {
        if (failInspection) return route.fulfill({ status: 503, json: {} });
        return route.fulfill({ json: {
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
    const input = page.getByLabel(zh ? '试行备份 ID' : 'Trial backup ID');
    const check = page.getByRole('button', { name: zh ? '检查此备份' : 'Check this backup', exact: true });
    const results = page.getByRole('region', { name: zh ? '实例启动前置检查' : 'Instance startup checks' });
    await expect(results).toHaveCount(0);
    await input.fill(preflightID);
    await check.click();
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
  await activationPage.getByLabel('Trial backup ID').fill(backupID);
  const restoreButton = activationPage.getByRole('button', { name: 'Restore and enable isolated runtime', exact: true });
  await expect(restoreButton).toBeEnabled();
  await restoreButton.focus();
  await activationPage.keyboard.press('Enter');
  await expect(activationPage.getByText(/Task .* running/)).toBeVisible();
  const activation = activationPage.getByRole('button', { name: 'Enable isolated runtime', exact: true });
  await expect(activation).toHaveCount(0);
  restore = completedRestore;
  await expect.poll(() => proofChecks, { timeout: 15_000 }).toBe(3);
  await expect(activationPage).toHaveURL(origin + '/login?restored=1');
  assert.deepEqual(await activationPage.evaluate(() => [
    localStorage.getItem('access_token'), localStorage.getItem('refresh_token'),
  ]), [null, null]);
  await activationPage.close();
  console.log('Trial backup selection, workspace payload, keyboard, locale layouts and isolated runtime activation passed');
} finally {
  try { await browser?.close(); } finally { await server.close(); }
}
