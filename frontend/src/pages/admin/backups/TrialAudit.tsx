import { useEffect, useRef, useState } from 'react';
import { Badge, Button, Spinner } from '@fluentui/react-components';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';

type AuditEntry = {
  seq: string;
  at_ms: number;
  actor_id: number;
  action: string;
  result: string;
  automatic: boolean;
  object_id?: string;
  details: {
    enabled?: boolean;
    time?: string;
    weekday?: number;
    keep?: number;
    days?: number;
    scope?: string;
    warning?: number;
    count?: number;
  };
};
type Page = { items: AuditEntry[]; more: boolean };

const labels: Record<string, [string, string]> = {
  archive_cleanup: ['提交归档清理', 'Submit archive cleanup'],
  archive_check: ['归档接管预检', 'Check archived environment'], archive_resume: ['恢复归档环境', 'Resume archived environment'],
  verify_import: ['校验导入副本', 'Verify imported copy'], delete_import: ['删除导入副本', 'Delete imported copy'],
  download: ['下载交付包', 'Download package'], backup: ['创建备份', 'Create backup'], retry: ['重试备份', 'Retry backup'],
  restore: ['恢复备份', 'Restore backup'], import: ['导入交付包', 'Import package'], reset_restore: ['重置恢复端', 'Reset restore site'],
  activate: ['启用恢复站点', 'Activate restored site'], edit: ['编辑备份信息', 'Edit backup details'],
  lock: ['锁定备份', 'Lock backup'], unlock: ['解锁备份', 'Unlock backup'], delete: ['删除备份', 'Delete backup'],
  prune: ['按策略删除', 'Delete by policy'], cleanup: ['执行清理', 'Run cleanup'],
  offsite_retention: ['异地保留策略', 'Offsite retention'],
  offsite_import: ['从异地导入备份', 'Import offsite backup'],
  offsite_test: ['测试异地存储', 'Test offsite storage'], offsite_save: ['配置异地存储', 'Configure offsite storage'],
  schedule: ['定时备份设置', 'Schedule settings'], retention: ['保留策略', 'Retention policy'],
  verification_plan: ['自动校验设置', 'Check schedule'], verify: ['校验备份', 'Check backup'], verify_all: ['校验全部', 'Check all backups'],
  running: ['已开始', 'Started'], accepted: ['已受理', 'Accepted'], succeeded: ['成功', 'Succeeded'], rejected: ['未受理', 'Rejected'],
  failed: ['失败', 'Failed'], partial: ['部分完成', 'Partial'], busy: ['任务占用', 'Busy'], issues: ['发现异常', 'Issues found'],
  empty: ['无可校验备份', 'Nothing to check'], all: ['全部备份', 'All backups'], manual: ['手动备份', 'Manual backups'], scheduled: ['定时备份', 'Scheduled backups'],
};

export default function TrialAudit({ revision }: { revision: string }) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const [open, setOpen] = useState(false);
  const [filter, setFilter] = useState('');
  const [cursors, setCursors] = useState<string[]>([]);
  const [page, setPage] = useState<Page>();
  const [error, setError] = useState(false);
  const [retry, setRetry] = useState(0);
  const region = useRef<HTMLDivElement>(null);
  const before = cursors.at(-1);
  const title = zh ? '操作审计' : 'Activity log';
  const label = (key: string) => labels[key]?.[zh ? 0 : 1] ?? key;
  const filters = zh
    ? [['', '全部'], ['download', '下载'], ['delete', '删除与清理'], ['restore', '导入与恢复'], ['policy', '策略变更']]
    : [['', 'All'], ['download', 'Downloads'], ['delete', 'Deletions and cleanup'], ['restore', 'Import and restore'], ['policy', 'Policy changes']];

  useEffect(() => {
    if (!open) return;
    const controller = new AbortController();
    let pending = false;
    async function load() {
      if (pending || controller.signal.aborted) return;
      pending = true;
      try {
        const { data } = await api.get<Page>('/admin/system-backup/trial/audit', {
          params: { filter: filter || undefined, before }, signal: controller.signal, timeout: 15_000,
        });
        if (!controller.signal.aborted) { setPage(data); setError(false); }
      } catch {
        if (!controller.signal.aborted) setError(true);
      } finally { pending = false; }
    }
    void load();
    const timer = before ? undefined : window.setInterval(load, 30_000);
    window.addEventListener('focus', load);
    window.addEventListener('online', load);
    return () => {
      controller.abort();
      window.clearInterval(timer);
      window.removeEventListener('focus', load);
      window.removeEventListener('online', load);
    };
  }, [open, before, filter, retry, revision]);

  function navigate(next: string[]) {
    setCursors(next);
    setPage(undefined);
    setError(false);
    region.current?.focus();
  }
  function details(item: AuditEntry) {
    const d = item.details;
    if (item.object_id) return <code>{item.object_id}</code>;
    if (d.count != null) return zh ? '已删除 ' + d.count + ' 份' : d.count + ' removed';
    if (d.enabled == null) return '—';
    const enabled = d.enabled ? (zh ? '已启用' : 'Enabled') : (zh ? '已暂停' : 'Paused');
    if (d.scope) return [
      label(d.scope), zh ? '保留 ' + d.keep + ' 份' : 'Keep ' + d.keep,
      d.days != null ? (zh ? '至少 ' + d.days + ' 天' : 'Min. ' + d.days + ' days') : null,
      (zh ? '预警线 ' : 'Threshold ') + d.warning + '%', (zh ? '自动清理' : 'Auto-cleanup ') + enabled,
    ].filter(Boolean).join(' · ');
    const day = d.weekday == null || d.weekday === -1 ? (zh ? '每天' : 'Daily')
      : new Date(Date.UTC(2023, 0, 1 + d.weekday)).toLocaleDateString(locale, { weekday: 'long', timeZone: 'UTC' });
    return [enabled, day, d.time].join(' · ');
  }

  const last = page?.items.at(-1)?.seq;
  const touch = 'max-md:!min-h-11';
  return <details className="app-panel min-w-0 space-y-3 p-4 text-sm" onToggle={event => {
    if (event.target === event.currentTarget) setOpen(event.currentTarget.open);
  }}>
    <summary className="cursor-pointer font-semibold">{title}</summary>
    {open && <>
      <div className="flex flex-wrap gap-2" role="group" aria-label={zh ? '筛选操作' : 'Filter actions'}>
        {filters.map(([key, name]) => <Button key={key} className={touch} aria-pressed={filter === key}
          appearance={filter === key ? 'primary' : 'secondary'} onClick={() => {
            if (key !== filter) { setFilter(key); setCursors([]); setPage(undefined); setError(false); }
          }}>{name}</Button>)}
      </div>
      {error && <div role="alert" className="flex flex-wrap items-center gap-2">
        {page ? (zh ? '同步失败，显示上次读取的记录。' : 'Sync failed. Showing previous records.')
          : (zh ? '审计记录读取失败。' : 'Could not load activity.')}
        <Button className={touch} onClick={() => { region.current?.focus(); setRetry(n => n + 1); }}>{zh ? '重试' : 'Retry'}</Button>
      </div>}
      <div role="region" aria-label={title} ref={region} tabIndex={0} className="min-w-0 overflow-x-auto focus-visible:outline-2 focus-visible:outline-[var(--cm-focus)]">
        {!page ? !error && <Spinner size="small" label={zh ? '正在读取审计记录…' : 'Loading activity…'} />
          : !page.items.length ? <p role="status">{zh ? '暂无匹配的审计记录' : 'No matching activity'}</p>
          : <table className="w-full whitespace-nowrap text-left">
            <thead className="text-[var(--cm-muted)]"><tr>
              {(zh ? ['时间 (UTC+8)', '操作', '结果', '管理员', '触发方式', '对象编号或设置']
                : ['Time (UTC+8)', 'Action', 'Result', 'Admin', 'Trigger', 'Object ID or settings'])
                .map(name => <th key={name} scope="col" className="py-2 pe-5 font-semibold">{name}</th>)}
            </tr></thead>
            <tbody>{page.items.map(item => <tr key={item.seq} className="border-t border-[var(--cm-border-subtle)]">
              <td className="py-3 pe-5 tabular-nums">{new Date(item.at_ms).toLocaleString(locale, { timeZone: 'Asia/Shanghai', hourCycle: 'h23' })}</td>
              <td className="pe-5">{label(item.action)}</td>
              <td className="pe-5"><Badge appearance="outline" color={item.result === 'succeeded' ? 'success'
                : item.result === 'failed' ? 'danger' : ['running', 'accepted'].includes(item.result) ? 'informative' : 'warning'}>{label(item.result)}</Badge></td>
              <td className="pe-5">#{item.actor_id}</td>
              <td className="pe-5">{item.automatic ? (zh ? '自动' : 'Automatic') : (zh ? '手动' : 'Manual')}</td>
              <td>{details(item)}</td>
            </tr>)}</tbody>
          </table>}
      </div>
      {(before || page?.more) && <div className="flex flex-wrap items-center justify-end gap-2">
        <span aria-live="polite">{zh ? '第 ' + (cursors.length + 1) + ' 页' : 'Page ' + (cursors.length + 1)}</span>
        <Button className={touch} disabled={!before} onClick={() => navigate(cursors.slice(0, -1))}>{zh ? '上一页' : 'Previous'}</Button>
        <Button className={touch} disabled={!page?.more || !last} onClick={() => last && navigate([...cursors, last])}>{zh ? '下一页' : 'Next'}</Button>
      </div>}
    </>}
  </details>;
}
