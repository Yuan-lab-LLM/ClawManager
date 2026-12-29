import { useEffect, useState } from 'react';
import { Button, Link, MessageBar, MessageBarBody, Spinner } from '@fluentui/react-components';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';
import type { HistoryFilter } from './TrialHistory';

type Overview = {
  pending?: boolean;
  retained: number;
  scheduled: number;
  locked: number;
  rechecked: number;
  last_success_ms: number;
  last_failure_ms: number;
  recent_success: number;
  recent_failure: number;
  changed: number;
  unavailable: number;
  deleting: number;
};

export default function TrialOverview({ revision, showRecords }: {
  revision: string;
  showRecords: (filter: HistoryFilter) => void;
}) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const [data, setData] = useState<Overview>();
  const [failed, setFailed] = useState(false);
  const [retry, setRetry] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    let pending = false;
    async function load() {
      if (pending || controller.signal.aborted) return;
      pending = true;
      try {
        const response = await api.get<Overview>('/admin/system-backup/trial/overview', { signal: controller.signal });
        if (!controller.signal.aborted) {
          setData(response.data);
          setFailed(false);
        }
      } catch {
        if (!controller.signal.aborted) setFailed(true);
      } finally { pending = false; }
    }
    void load();
    const timer = window.setInterval(load, 30_000);
    window.addEventListener('focus', load);
    window.addEventListener('online', load);
    return () => {
      controller.abort();
      window.clearInterval(timer);
      window.removeEventListener('focus', load);
      window.removeEventListener('online', load);
    };
  }, [revision, retry]);

  const label = zh ? '备份概览' : 'Backup overview';
  const panel = 'app-panel min-w-0 space-y-3 p-4 text-sm';
  const error = failed && <div className="flex flex-wrap items-center gap-2" role="alert">
    {data ? (zh ? '概览同步失败，当前显示上次读取的数据。' : 'Sync failed. Showing previous results.')
      : (zh ? '无法读取备份概览。' : 'Could not load the backup overview.')}
    <Button className="max-md:!min-h-11" onClick={() => setRetry(n => n + 1)}>{zh ? '重试' : 'Retry'}</Button>
  </div>;
  if (!data) return <section aria-label={label} className={panel}>{error ||
    <Spinner size="small" label={zh ? '正在读取备份概览…' : 'Loading backup overview…'} />}</section>;

  const n = (v: number) => v.toLocaleString(locale);
  const ended = data.recent_success + data.recent_failure;
  const rate = ended ? (data.recent_success / ended).toLocaleString(locale, { style: 'percent', maximumFractionDigits: 1 }) : '—';
  const last = data.last_success_ms ? new Date(data.last_success_ms) : undefined;
  const zone = 'Asia/Shanghai';
  const failedLast = !data.pending && data.last_failure_ms > data.last_success_ms;
  const warnings = [
    data.changed > 0 && (zh ? `${n(data.changed)} 份校验不符` : `${n(data.changed)} mismatched`),
    data.unavailable > 0 && (zh ? `${n(data.unavailable)} 份无法读取` : `${n(data.unavailable)} unreadable`),
    data.deleting > 0 && (zh ? `${n(data.deleting)} 份删除未完成` : `${n(data.deleting)} incomplete deletions`),
  ].filter(Boolean);
  const risk = !data.retained
    ? (last ? (zh ? '当前没有保留的备份。' : 'No backups remain.') : (zh ? '尚无成功备份。' : 'No successful backups yet.'))
    : !data.recent_success ? (zh ? '近 7 天没有成功备份。' : 'No successful backups in the last 7 days.') : '';
  const cell = 'min-w-0 space-y-1 break-words';
  const value = 'text-2xl font-semibold tabular-nums text-[var(--cm-ink)]';
  const action = 'max-md:!inline-flex max-md:!min-h-11 max-md:items-center';
  return <section className={panel} aria-label={label}>
    <dl className="grid grid-cols-2 gap-x-4 gap-y-4 text-[var(--cm-muted)] lg:grid-cols-4">
      <div className={cell}>
        <dt>{zh ? '当前保留备份' : 'Retained backups'}</dt>
        <dd className={value}>{n(data.retained)}</dd>
        <dd>{zh ? `定时 ${n(data.scheduled)} · 手动 ${n(data.retained - data.scheduled)}`
          : `${n(data.scheduled)} scheduled · ${n(data.retained - data.scheduled)} manual`}
          {data.locked > 0 && <> · <Link as="button" className={action} onClick={() => showRecords('locked')}>
            {zh ? `已锁定 ${n(data.locked)} 份` : `${n(data.locked)} locked`}</Link></>}
        </dd>
      </div>
      <div className={cell}>
        <dt>{zh ? '最近备份成功时间' : 'Last successful backup'}</dt>
        <dd className={value}>{last ? last.toLocaleTimeString(locale, { timeZone: zone, hourCycle: 'h23' }) : '—'}</dd>
        <dd>{last ? last.toLocaleDateString(locale, { timeZone: zone }) + ' (UTC+8)' : (zh ? '暂无记录' : 'No record')}</dd>
      </div>
      <div className={cell}>
        <dt>{zh ? '近 7 天成功率' : 'Success rate · 7 days'}</dt>
        <dd className={value}>{rate}</dd>
        <dd>{ended ? <>{zh ? `成功 ${n(data.recent_success)} 次` : `${n(data.recent_success)} succeeded`} · {data.recent_failure
          ? <Link as="button" className={action} onClick={() => showRecords('failed')}>{zh ? `失败 ${n(data.recent_failure)} 次` : `${n(data.recent_failure)} failed`}</Link>
          : (zh ? '失败 0 次' : '0 failed')}</> : (zh ? '暂无已结束任务' : 'No completed runs')}</dd>
      </div>
      <div className={cell}>
        <dt>{zh ? '复检通过 / 当前保留' : 'Rechecked successfully / retained'}</dt>
        <dd className={value}>{data.retained ? n(data.rechecked) + ' / ' + n(data.retained) : '—'}</dd>
        <dd>{zh ? `尚未复检 ${n(data.retained - data.rechecked - data.changed - data.unavailable)} 份`
          : `${n(data.retained - data.rechecked - data.changed - data.unavailable)} not yet rechecked`}</dd>
      </div>
    </dl>
    {error}
    {(data.pending || failedLast || risk || warnings.length > 0) && <MessageBar intent={failedLast ? 'error' : 'warning'} layout="multiline">
      <MessageBarBody>
        <span className="flex min-w-0 flex-wrap items-center gap-x-5 gap-y-1">
          {data.pending && <Link as="button" className={action} onClick={() => showRecords('unknown')}>
            {zh ? '最近一次备份状态待确认，查看记录' : 'Last backup status unknown. View records'}</Link>}
          {failedLast && <Link as="button" className={action} onClick={() => showRecords('failures')}>
            {zh ? '最近一次备份失败，查看记录' : 'Last backup failed. View records'}</Link>}
          {risk && <span>{risk}</span>}
          {warnings.length > 0 && <span className="flex min-w-0 flex-wrap items-center gap-x-2">
            <span>{warnings.join(' · ')}</span>
            <Link as="button" className={action} onClick={() => showRecords('issues')}>{zh ? '查看异常归档' : 'Review affected archives'}</Link>
          </span>}
        </span>
      </MessageBarBody>
    </MessageBar>}
  </section>;
}
