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

  async function open({ locale = 'en', width = 1440, runtime = 'hermes', mode = 'lite', history, backupOptions, teamID, teamIDs, gateway = false, skillHub = false, resources = false, liteSite = false, custom = true, taskError, counts }) {
    const page = await browser.newPage({ viewport: { width, height: 900 } });
    const submissions = [];
    const teamSubmissions = [];
    let fixtureTask = null;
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
        case 'preview':
          assert.equal(request.method(), 'POST');
          assert.equal(request.postDataJSON().mode, 'all');
          return route.fulfill({ json: { lite_site: true, counts, excluded_pro: 3, excluded_pro_ids: [47, 48, 49], totals: { users: 1103, instances: 4205, teams: 2 } } });
        case 'history':
        case 'verify': {
          const entry = { id: 'a'.repeat(32), kind: 'backup', started_ms: 1700000000000, actor_id: 10,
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
  await remove.click();
  await expect(whole.page.getByRole('dialog')).toBeVisible();
  await whole.page.keyboard.press('Escape');
  await expect(remove).toBeFocused();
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
    const input = page.getByLabel(zh ? '备份 ID' : 'Backup ID');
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
  await activationPage.getByLabel('Backup ID').fill(backupID);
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
    const backupInput = resetPage.getByLabel(chinese ? '备份 ID' : 'Backup ID');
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
      const requestError = resetPage.getByText('请求失败，请检查就绪状态后重试。', { exact: true });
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
