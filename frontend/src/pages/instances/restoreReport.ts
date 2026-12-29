import { translate, type Locale } from '../../lib/i18n';
import api from '../../services/api';
import { getIEIRuntimePresentation } from '../../lib/ieiRuntimeCatalog';
import type { getTrialRuntimeResult } from '../../services/trialRuntimeResult';

type Result = Awaited<ReturnType<typeof getTrialRuntimeResult>>;
type Report = {
  backup_id: string;
  restore_run_id: string;
  generated_at: string;
  verified_manifest_counts?: Record<string, number>;
  teams: number[];
  instances: {
    instance_id: number;
    runtime: string;
    mode: string;
    current_status: string;
    has_workspace: boolean;
    site_workspace: boolean;
    indexed_sessions?: number;
  }[];
};

export function restoredStatusLabel(locale: Locale, status: string) {
  const zh = locale.startsWith('zh');
  return translate(zh ? 'zh' : locale, 'status.' + status) ?? (zh ? '未知' : 'Unknown');
}

// Build an offline document. Restored names and all other data are text only.
export function buildRestoreReport(report: Report, result: Result, locale: Locale) {
  if (report.restore_run_id !== result.restore_run_id || report.backup_id !== result.backup_id) {
    throw new Error('Restore run changed');
  }
  const zh = locale.startsWith('zh');
  const number = new Intl.NumberFormat(locale);
  const generated = new Date(report.generated_at);
  const title = zh ? '恢复验收报告' : 'Restore acceptance report';
  const doc = document.implementation.createHTMLDocument(title);
  doc.documentElement.lang = locale;
  const charset = doc.createElement('meta');
  charset.setAttribute('charset', 'utf-8');
  doc.head.prepend(charset);
  const policy = doc.createElement('meta');
  policy.httpEquiv = 'Content-Security-Policy';
  policy.content = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'";
  const viewport = doc.createElement('meta');
  viewport.name = 'viewport';
  viewport.content = 'width=device-width, initial-scale=1';
  const style = doc.createElement('style');
  style.textContent = `
    body { font: 14px/1.55 "Segoe UI",sans-serif; margin: auto; max-width: 1080px; padding: 24px; color: #242424 }
    h1 { font-size: 24px; margin: 0 0 4px } h2 { font-size: 16px; margin: 24px 0 8px }
    p { margin: 4px 0; color: #424242; overflow-wrap: anywhere }
    strong { display: block; margin: 20px 0 8px; font-size: 20px }
    section { overflow: auto }
    table { border-collapse: collapse; width: 100%; text-align: left }
    tr { break-inside: avoid }
    th,td { padding: 8px 12px; border-bottom: 1px solid #d1d1d1; white-space: nowrap }
    th { background: #f5f5f5; font-weight: 600 }
    td:first-child span {
      display: inline-block; max-width: 24em; overflow: hidden; vertical-align: bottom; text-overflow: ellipsis
    }
    td:first-child span:focus-visible { outline: 2px solid currentColor; outline-offset: -2px }
    td:first-child span:focus { max-width: none }
    @media (max-width: 768px) { td:first-child span { max-width: 18em } }
    @media print {
      body { padding: 0; font-size: 10pt } section { overflow: visible }
      th,td { padding: 4px } h2 { break-after: avoid }
      td:first-child span, td:first-child span:focus { max-width: 22ch }
    }`;
  doc.head.append(policy, viewport, style);
  function add(tag: string, content: string, parent: HTMLElement = doc.body) {
    const node = doc.createElement(tag);
    node.textContent = content;
    parent.append(node);
    return node;
  }
  const names = new Map(result.instances.map(i => [i.instance_id, i.name]));
  const teams = new Map((result.teams?.length ? result.teams : result.team ? [result.team] : []).map(i => [i.team_id, i.name]));
  const table = doc.createElement('table');
  const header = table.createTHead().insertRow();
  const body = table.createTBody();
  for (const label of zh ? ['实例', '类型', '当前状态', '历史会话', '工作区']
    : ['Instance', 'Type', 'Current status', 'Session history', 'Workspace']) {
    add('th', label, header).setAttribute('scope', 'col');
  }
  for (const instance of report.instances) {
    const id = instance.instance_id;
    const row = body.insertRow();
    const runtime = getIEIRuntimePresentation(instance.runtime);
    const first = row.insertCell();
    const name = add('span', names.get(id) || (zh ? '实例' : 'Instance'), first);
    name.title = name.textContent ?? '';
    if (name.title.length > 18) name.tabIndex = 0;
    first.append(' #' + id);
    const values = [
      runtime.name + ' · ' + (instance.mode === 'pro' ? 'Pro' : 'Lite'),
      restoredStatusLabel(locale, instance.current_status),
      instance.site_workspace ? (zh ? '随整站恢复' : 'Site restore')
        : instance.indexed_sessions ? number.format(instance.indexed_sessions) + (zh ? ' 场' : '') : (zh ? '无会话索引' : 'None indexed'),
      instance.has_workspace ? (zh ? '已包含' : 'Included') : (zh ? '未包含' : 'Not included'),
    ];
    for (const value of values) row.insertCell().textContent = value;
  }
  add('h1', title);
  const time = new Intl.DateTimeFormat(locale, { dateStyle: 'medium', timeStyle: 'long' }).format(generated);
  add('p', (zh ? '生成时间  ' : 'Generated  ') + time);
  const counts = report.verified_manifest_counts;
  if (!counts) add('p', zh ? '仅列出当前账号可见的恢复内容。' : 'Only content visible to your account is listed.');
  add('strong', zh ? '恢复内容' : 'Restored content');
  const resources = [
    [zh ? '独立实例' : 'Individual instances', report.instances.length],
    [zh ? '团队' : 'Teams', report.teams.length],
    [zh ? '账号' : 'Accounts', counts?.users],
    [zh ? '模型' : 'Models', counts?.llm_models],
    [zh ? '技能' : 'Skills', counts?.skills],
    [zh ? '配置包' : 'Configuration bundles', counts?.openclaw_config_bundles],
  ] as const;
  add('p', resources.flatMap(([label, n]) => n == null ? [] : [label + ' ' + number.format(n)]).join('   ·   '));
  const services = [
    result.ai_gateway && (zh ? 'AI 网关' : 'AI Gateway'),
    result.skill_hub && 'Skill Hub',
    result.resources && (zh ? '平台设置、扫描报告、出站例外' : 'Platform settings, scan reports, egress exceptions'),
  ].filter(Boolean);
  if (services.length) add('p', services.join(zh ? '、' : ', '));
  if (report.teams.length) add('p', (zh ? '团队名称  ' : 'Team names  ') + report.teams.map(id => teams.get(id) || (zh ? '团队 #' : 'Team #') + id).join(zh ? '、' : ', '));
  if (report.instances.length) {
    add('h2', zh ? '实例明细' : 'Instance details');
    add('section', '').append(table);
  }
  return '<!doctype html>\n' + doc.documentElement.outerHTML;
}

export async function downloadRestoreReport(result: Result, locale: Locale) {
  const { data } = await api.get<Report>('/trial-runtime/report', { params: { restore_run_id: result.restore_run_id } });
  const html = buildRestoreReport(data, result, locale);
  const link = document.createElement('a');
  link.href = URL.createObjectURL(new Blob([html], { type: 'text/html;charset=utf-8' }));
  link.download = (locale.startsWith('zh') ? '恢复验收报告-' : 'restore-report-') + data.generated_at.slice(0, 10) + '.html';
  link.click();
  window.setTimeout(() => URL.revokeObjectURL(link.href), 1000);
}
