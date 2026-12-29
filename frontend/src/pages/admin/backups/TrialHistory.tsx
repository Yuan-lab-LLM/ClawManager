import { useEffect, useImperativeHandle, useRef, useState, type Ref } from 'react';
import { Search20Regular, Dismiss16Regular } from '@fluentui/react-icons';
import OffsiteStatus, { type OffsiteCopy } from './OffsiteStatus';
import { RestoreChecks } from './TrialRestoreChecks';
import type { RestoreCheck } from './trialCheckLabels';
import { downloadRestoreRecord } from './trialRestoreRecord';
import { Badge, Button, Input } from '@fluentui/react-components';
import { RestoreIssue } from './TrialRestoreDiagnostics';
import ConfirmDialog from '../../../components/ConfirmDialog';
import { isAxiosError } from 'axios';
import api from '../../../services/api';
import { useI18n } from '../../../contexts/I18nContext';
import TrialBackupDetails from './TrialBackupDetails';

export type Entry = {
  offsite?: OffsiteCopy;
  restore_checks?: RestoreCheck[];
  checked_ms?: number; check_result?: string;
  locked_by?: number; lock_revision?: string;
  name?: string; notes?: string; deleted_by?: number; retryable?: boolean; retry_of?: string;
  id: string; scheduled_ms?: number; live_workspace?: boolean; kind: string; status: string; started_ms: number; finished_ms?: number;
  stage: string; error?: string; actor_id: number; archive_bytes?: number;
  backup_id?: string; backup_mode?: string; ciphertext_sha256?: string;
  progress?: { completed: number; total: number; instance_id?: string };
  counts?: Record<string, number>; archive?: string; readback_verified: boolean;
};
const endpoint = '/admin/system-backup/trial/history';

export type HistoryFilter = 'failed' | 'failures' | 'locked' | 'issues' | 'unknown';
export type HistoryHandle = {
  show: (filter: HistoryFilter) => void;
  showRestore: (backupID?: string, result?: 'unknown' | 'failed' | 'reset') => void;
};

function reveal(container: HTMLDetailsElement | null, heading: HTMLElement | null) {
  if (!container) return;
  container.open = true;
  heading?.focus({ preventScroll: true });
  heading?.scrollIntoView({ block: 'start' });
}

export default function TrialHistory({ ref, revision, source, onArchiveChange, disabled, label, download, onChange, retryRestore }: {
  ref?: Ref<HistoryHandle>;
  source: boolean; onArchiveChange: () => void;
  onChange: (deleted?: string) => void; retryRestore: (entry: Entry) => Promise<void>;
  revision: string; disabled: boolean; label: (key: string) => string; download: (entry: Entry) => void;
}) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const container = useRef<HTMLDetailsElement>(null);
  const heading = useRef<HTMLElement>(null);
  const searchButton = useRef<HTMLButtonElement>(null);
  const [search, setSearch] = useState(false);
  const [query, setQuery] = useState('');
  const [outcome, setOutcome] = useState('');
  const q = query.trim();
  const invalidQuery = !!q && !/^[0-9a-f]{1,32}$/i.test(q);
  const [filter, setFilter] = useState<HistoryFilter>();
  const [open, setOpen] = useState(false);
  const [page, setPage] = useState(1);
  const [retry, setRetry] = useState(0);
  const [result, setResult] = useState<{ items: Entry[]; more: boolean }>();
  const [failed, setFailed] = useState(false);
  const [checking, setChecking] = useState('');
  const [verifyError, setVerifyError] = useState('');
  const [unlocking, setUnlocking] = useState<Entry>();
  const [verifying, setVerifying] = useState('');
  const [removing, setRemoving] = useState<Entry>();
  const [error, setError] = useState('');
  const [needsFull, setNeedsFull] = useState(false);
  const [editing, setEditing] = useState<Entry>();
  const names: Record<string, string> = zh ? {
    deleted: '归档已删除', deleting: '删除未完成', backup: '备份', restore: '恢复', unknown: '状态待确认', present: '文件存在', changed: '归档校验异常',
    unavailable: '归档不可用', verified: '归档校验通过',
  } : {
    deleted: 'Archive deleted', deleting: 'Deletion incomplete', backup: 'Backup', restore: 'Restore', unknown: 'Status unknown', present: 'Files present', changed: 'Archive mismatch',
    unavailable: 'Archive unavailable', verified: 'Archive verified',
  };

  const filters = zh
    ? { failures: '失败的备份', failed: '近 7 天失败的备份', locked: '已锁定的备份', issues: '异常归档', unknown: '状态待确认的备份' }
    : { failures: 'Failed backups', failed: 'Failed backups in the last 7 days', locked: 'Locked backups', issues: 'Affected archives', unknown: 'Backups with unknown status' };

  useImperativeHandle(ref, () => ({
    show(next) {
      if (!container.current) return;
      setPage(1);
      setResult(undefined);
      setFailed(false);
      setFilter(next);
      setRetry(n => n + 1);
      reveal(container.current, heading.current);
    },
    showRestore(backupID = '', result) {
      setPage(1);
      setQuery(backupID);
      setSearch(!!backupID);
      setOutcome(result ?? '');
      setResult(undefined);
      setFailed(false);
      setRetry(n => n + 1);
      reveal(container.current, heading.current);
    },
  }), []);

  const hasPendingCopies = !!result?.items.some(entry => entry.offsite && entry.offsite.status !== 'verified');
  useEffect(() => {
    if (!open || invalidQuery) return;
    const controller = new AbortController();
    let loading = false;
    async function load() {
      if (loading || controller.signal.aborted) return;
      loading = true;
      try {
        const { data } = await api.get<{ items: Entry[]; more: boolean }>(endpoint, {
          params: source ? { page, filter } : { page, result: outcome || undefined, q: q || undefined },
          signal: controller.signal, timeout: 15000,
        });
        if (!controller.signal.aborted) {
          if (page > 1 && !data.items.length) { setPage(1); setResult(undefined); }
          else setResult(data);
          setFailed(false);
        }
      } catch {
        if (!controller.signal.aborted) setFailed(true);
      } finally { loading = false; }
    }
    const delay = window.setTimeout(load, q ? 200 : 0);
    const sync = !source || filter === 'unknown' || hasPendingCopies;
    const timer = sync ? window.setInterval(load, 30000) : undefined;
    if (sync) {
      window.addEventListener('focus', load);
      window.addEventListener('online', load);
    }
    return () => {
      controller.abort();
      window.clearTimeout(delay);
      window.clearInterval(timer);
      window.removeEventListener('focus', load);
      window.removeEventListener('online', load);
    };
  }, [open, revision, page, retry, filter, source, outcome, q, invalidQuery, hasPendingCopies]);

  async function verify(id: string) {
    setChecking(id);
    setVerifyError('');
    setVerifying(id);
    try {
      const { data } = await api.post<Entry>(endpoint + '/' + id + '/verify', undefined, { timeout: 0 });
      setResult((prev) => prev && { ...prev, items: prev.items.map(item => item.id === id ? data : item) });
    } catch { setVerifyError(id); }
    finally { setChecking(''); setVerifying(''); onArchiveChange(); if (filter === 'issues') setRetry(n => n + 1); }
  }
  async function apply(entry: Entry, action: 'delete' | 'save' | 'retry' | 'lock') {
    setChecking(entry.id);
    setError('');
    const url = endpoint + '/' + entry.id;
    try {
      if (action === 'lock') {
        const { data } = await api.put<Pick<Entry, 'locked_by' | 'lock_revision'>>(url + '/lock',
          { locked: !entry.locked_by, revision: entry.lock_revision ?? '' },
          { headers: { 'If-Match': '"' + entry.ciphertext_sha256 + '"' } });
        setResult(prev => prev && { ...prev, items: prev.items.map(item => item.id === entry.id ? { ...item, ...data } : item) });
      } else if (action === 'delete') {
        await api.delete(url, { headers: { 'If-Match': '"' + entry.ciphertext_sha256 + '"' }, timeout: 0 });
        onChange(entry.id);
      } else if (action === 'save') {
        await api.put(url, { name: entry.name ?? '', notes: entry.notes ?? '' });
        setEditing(undefined);
      } else if (entry.kind === 'backup') {
        await api.post(url + '/retry');
        setFilter(undefined);
        navigate(1);
        heading.current?.focus();
        onChange();
      } else {
        await retryRestore(entry);
      }
    } catch (err) {
      setNeedsFull(action === 'delete' && isAxiosError(err) && err.response?.data?.code === 'another_full_backup_required');
      setError(entry.id);
    }
    finally {
      setChecking('');
      setRemoving(undefined);
      setUnlocking(undefined);
      if (action === 'lock') onArchiveChange();
      setRetry(v => v + 1);
    }
  }

  function navigate(next: number) { setFailed(false); setResult(undefined); setPage(next); }
  function searchFor(value: string) {
    if (value.trim() !== q) navigate(1);
    setQuery(value);
  }
  function closeSearch() {
    searchFor('');
    setSearch(false);
    requestAnimationFrame(() => searchButton.current?.focus());
  }
  const IdentifierGroup = source ? 'div' : 'details';
  const outcomes = zh
    ? [['', '全部'], ['succeeded', '恢复成功'], ['failed', '恢复失败'], ['unknown', '状态待确认'], ['reset', '清空操作记录']]
    : [['', 'All'], ['succeeded', 'Successful restores'], ['failed', 'Failed restores'], ['unknown', 'Status unknown'], ['reset', 'Resets']];
  const searchLabel = zh ? '搜索备份或任务 ID' : 'Search backup or task ID';
  const touch = 'max-md:!min-h-11';
  return <details ref={container} className="app-panel min-w-0 space-y-3 p-4 text-sm" onToggle={event => {
    if (event.target === event.currentTarget) setOpen(event.currentTarget.open);
  }}>
    <summary ref={heading} className="cursor-pointer scroll-mt-16 font-semibold">{zh ? '备份与恢复记录' : 'Backup and restore history'}</summary>
    {open && source && !filter && <Button className={touch} onClick={() => {
      setFilter('unknown');
      navigate(1);
      heading.current?.focus();
    }}>{zh ? '查看状态待确认的备份' : 'Show backups with unknown status'}</Button>}
    {filter && <div className="flex flex-wrap items-center gap-2">
      <strong>{filters[filter]}</strong>
      <Button className="max-md:!min-h-11" onClick={() => {
        setFilter(undefined);
        navigate(1);
        heading.current?.focus();
      }}>{zh ? '查看全部记录' : 'Show all records'}</Button>
    </div>}
    {open && !source && <div className="flex flex-wrap items-center gap-2">
      {outcomes.map(([key, name]) => <Button key={key} className={touch} aria-pressed={outcome === key}
        appearance={outcome === key ? 'primary' : 'subtle'} onClick={() => {
          if (key !== outcome) { setOutcome(key); navigate(1); }
        }}>{name}</Button>)}
      {search ? <Input className="min-w-0 max-w-full sm:w-80" autoFocus type="search" aria-label={searchLabel}
        placeholder={searchLabel} maxLength={32} value={query} aria-invalid={invalidQuery}
        onChange={(_, data) => searchFor(data.value)}
        onKeyDown={event => { if (event.key === 'Escape') { event.preventDefault(); closeSearch(); } }}
        contentAfter={<Button appearance="subtle" aria-label={zh ? '关闭记录搜索' : 'Close history search'}
          size="small" icon={<Dismiss16Regular />} onClick={closeSearch} />} />
        : <Button ref={searchButton} appearance="subtle" className={touch} icon={<Search20Regular />}
          aria-label={searchLabel} onClick={() => setSearch(true)} />}
    </div>}
    {!open ? null : invalidQuery ? <p role="alert" className="text-[var(--cm-error)]">
      {zh ? '请输入备份或任务 ID 中的数字或字母 a 至 f。' : 'Enter digits or letters a to f from a backup or task ID.'}
    </p> : failed ? <div role="alert">{zh ? '记录读取失败' : 'History unavailable'}
      <Button onClick={() => { setFailed(false); setRetry(retry + 1); }}>{zh ? '重试' : 'Retry'}</Button></div>
      : !result ? <p role="status">{zh ? '正在读取…' : 'Loading…'}</p>
      : <>
        {result.items.length === 0 && <p role="status">{filter || outcome || q ? (zh ? '没有符合条件的记录' : 'No matching records') : (zh ? '暂无记录' : 'No records')}</p>}
        {result.items.map(entry => <details key={entry.id} className="border-t border-[var(--cm-border-subtle)] pt-2">
          <summary className="cursor-pointer break-words py-2">
            {entry.name && <strong>{entry.name} · </strong>}
            {new Date(entry.started_ms).toLocaleString(locale)} · {entry.scheduled_ms ? (zh ? '定时备份' : 'Scheduled backup') : names[entry.kind] ?? label(entry.kind)} · {names[entry.status] ?? label(entry.status)}
            {!source && entry.backup_id && <span className="ms-2 whitespace-nowrap font-mono text-[var(--cm-muted)]" title={entry.backup_id}>
              {entry.backup_id.slice(0, 8)}…{entry.backup_id.slice(-6)}
            </span>}
            {entry.archive && <span role="status"> · {names[entry.archive]}</span>}
            {entry.offsite && <> · <OffsiteStatus copy={entry.offsite} compact /></>}
            {!!entry.locked_by && <Badge className="ms-2" appearance="outline" color="informative">{zh ? '已锁定' : 'Locked'}</Badge>}
          </summary>
          <div className="space-y-2 break-words pb-2">
            {source && entry.kind === 'backup' && entry.status === 'unknown' &&
              <p className="text-[var(--cm-warning)]">{entry.retryable
                ? (zh ? '未找到运行中的对应任务。重新备份将读取当前数据并生成新备份，原记录保留。'
                  : 'No active task matches this record. Retrying creates a new backup from current data and keeps this record.')
                : (zh ? '无法确认备份结果。请重新选择范围并创建备份。'
                  : 'The backup outcome is unknown. Select the scope again and create a new backup.')}</p>}
            {!source && entry.kind === 'restore' && entry.status === 'unknown' &&
              <p className="text-[var(--cm-warning)]">{zh
                ? '未找到运行中的对应任务。请先核对目标数据和操作审计，再决定是否重新恢复。'
                : 'No active task matches this record. Check target data and the activity log before retrying.'}</p>}
            {source && entry.status === 'succeeded' && (entry.scheduled_ms || entry.live_workspace) && <p>
              {entry.live_workspace ? (zh ? '已采集并复核本次工作区文件' : 'Current workspace files captured and verified')
                : (zh ? '此备份使用预制快照，工作区文件可能早于备份时间。' : 'Workspace files in this snapshot may predate the backup.')}
            </p>}
            {entry.notes && <p className="whitespace-pre-wrap">{entry.notes}</p>}
            {!!entry.checked_ms && entry.check_result && <p>{zh ? '最近校验' : 'Last check'} {new Date(entry.checked_ms).toLocaleString(locale)} · {names[entry.check_result]}</p>}
            {!!entry.locked_by && <p role="status">{zh ? `管理员 #${entry.locked_by} 已锁定此备份，手动删除和策略清理均已阻止。`
              : `Locked by admin #${entry.locked_by}. Manual deletion and policy cleanup are blocked.`}</p>}
            {entry.deleted_by && <p>{zh ? '删除人' : 'Deleted by'} #{entry.deleted_by}</p>}
            {entry.retry_of && <p className="break-all">{zh ? '原任务' : 'Original task'} {entry.retry_of}</p>}
            <div className="flex flex-wrap items-center gap-2">
              {!source && entry.kind === 'restore' && ['failed', 'succeeded'].includes(entry.status) &&
                <Button className={touch} onClick={() => downloadRestoreRecord(entry, zh, label)}>
                  {zh ? '下载恢复记录' : 'Download restore record'}
                </Button>}
              {editing?.id === entry.id ? <form className="grid w-full min-w-0 gap-2" onSubmit={event => {
                event.preventDefault();
                void apply(editing, 'save');
              }}>
                <label className="grid gap-1">{zh ? '名称' : 'Name'}
                  <input className="app-input min-w-0" maxLength={80} value={editing.name ?? ''}
                    onChange={e => setEditing({ ...editing, name: e.target.value })} /></label>
                <label className="grid gap-1">{zh ? '备注' : 'Notes'}
                  <textarea className="app-input min-w-0" maxLength={500} value={editing.notes ?? ''}
                    onChange={e => setEditing({ ...editing, notes: e.target.value })} /></label>
                <div className="flex gap-2">
                  <Button type="submit" disabled={disabled || !!checking}>{zh ? '保存' : 'Save'}</Button>
                  <Button type="button" disabled={!!checking} onClick={() => setEditing(undefined)}>{zh ? '取消' : 'Cancel'}</Button>
                </div>
              </form> : entry.finished_ms && <Button className={touch} disabled={disabled || !!checking} onClick={() => setEditing(entry)}>
                {zh ? '编辑名称和备注' : 'Edit name and notes'}</Button>}
              {!source && entry.kind === 'restore' && entry.status === 'unknown' && entry.retryable &&
                <Button className={touch} disabled={disabled || !!checking} onClick={() => void apply(entry, 'retry')}>
                  {zh ? '仅重新预检原备份' : 'Recheck original backup only'}
                </Button>}
              {entry.retryable && (entry.status === 'failed' || (source && entry.kind === 'backup' && entry.status === 'unknown')) && <Button className={touch} disabled={disabled || !!checking}
                onClick={() => void apply(entry, 'retry')}>{entry.kind === 'backup'
                  ? (zh ? '按原范围重新备份' : 'Retry with original scope')
                  : (zh ? '重新检查并准备恢复' : 'Recheck before retrying restore')}</Button>}
            </div>
            {error === entry.id && <p role="alert">{needsFull
              ? (zh ? '未找到另一份可校验通过的整站备份。请先完成一次整站备份，再删除此归档。'
                : 'No other full backup could be verified. Create a full backup before deleting this archive.')
              : zh ? '操作失败，请核对环境和归档后重试。' : 'Action failed. Check the environment and archive before retrying.'}</p>}
            <p>{zh ? '操作人' : 'Operator'} #{entry.actor_id}
              {entry.status !== 'unknown' ? ' · ' + label(entry.stage)
                : entry.stage && entry.stage !== 'done' && (zh ? ' · 最后记录的步骤为' : ' · Last recorded step was ') + label(entry.stage)}
              {entry.finished_ms && ' · ' + ((entry.finished_ms - entry.started_ms) / 1000).toFixed(1) + ' s'}
              {!!entry.archive_bytes && ' · ' + entry.archive_bytes.toLocaleString(locale) + ' B'}</p>
            {entry.kind === 'restore' && <RestoreChecks checks={entry.restore_checks} zh={zh} />}
            <IdentifierGroup className="space-y-1">
              {!source && <summary className="cursor-pointer py-1 text-[var(--cm-muted)]">
                {zh ? '任务编号与校验信息' : 'Task ID and verification'}
              </summary>}
              <p className="break-all">{zh ? '任务 ID' : 'Task ID'} {entry.id}</p>
              {entry.backup_id && <p className="break-all">{zh ? '备份 ID' : 'Backup ID'} {entry.backup_id}</p>}
              {entry.offsite?.version && <p className="break-all">{zh ? '异地副本版本' : 'Offsite version'} {entry.offsite.version}</p>}
              {entry.offsite?.sha256 && <p className="break-all">{zh ? '交付包' : 'Delivery'} SHA-256 {entry.offsite.sha256}</p>}
              {entry.ciphertext_sha256 && <p className="break-all">SHA-256 {entry.ciphertext_sha256}</p>}
            </IdentifierGroup>
            {!source && entry.kind === 'restore' && entry.status === 'succeeded' && entry.counts &&
              entry.counts.users != null && entry.counts.instances != null && <p className="font-semibold tabular-nums">
                {entry.counts.users.toLocaleString(locale)}{zh ? ' 个账号 · ' : ' accounts · '}
                {entry.counts.instances.toLocaleString(locale)}{zh ? ' 个实例' : ' instances'}
              </p>}
            {!!entry.progress?.total && <p>{zh ? '已处理工作区' : 'Workspaces processed'} {entry.progress.completed} / {entry.progress.total}
              {entry.progress.instance_id && ' · #' + entry.progress.instance_id}</p>}
            {entry.error && <p className="text-[var(--cm-error)]">{entry.kind === 'restore'
              ? <RestoreIssue code={entry.error} stage={entry.stage} zh={zh} label={label} /> : label(entry.error)}</p>}
            {entry.counts && (entry.kind !== 'restore' || entry.status === 'succeeded') && <TrialBackupDetails counts={entry.counts} restored={entry.kind === 'restore'} summaryClassName="cursor-pointer py-2" />}
            {entry.status === 'succeeded' && entry.archive && entry.archive !== 'deleted' && <div className="flex flex-wrap gap-2">
              <Button className="max-md:!min-h-11" disabled={disabled || !!checking} onClick={() => void verify(entry.id)}>
                {verifying === entry.id ? (zh ? '正在校验…' : 'Verifying…') : (zh ? '校验归档' : 'Verify archive')}
              </Button>
              <Button className="max-md:!min-h-11" disabled={disabled || !!checking || !['present', 'verified'].includes(entry.archive)}
                onClick={() => download(entry)}>{zh ? '重新下载' : 'Download again'}</Button>
              {source && entry.kind === 'backup' && entry.status === 'succeeded' && entry.readback_verified &&
                entry.ciphertext_sha256 && entry.archive !== 'deleting' &&
                <Button className="max-md:!min-h-11" disabledFocusable={disabled || !!checking}
                  onClick={() => entry.locked_by ? setUnlocking(entry) : void apply(entry, 'lock')}>
                  {entry.locked_by ? (zh ? '解除锁定' : 'Unlock backup') : (zh ? '锁定备份' : 'Lock backup')}
                </Button>}
              {(!entry.offsite || entry.offsite.status === 'verified') && !entry.locked_by && entry.ciphertext_sha256 && ['verified', 'present', 'deleting'].includes(entry.archive) &&
                <Button disabled={disabled || !!checking} onClick={() => setRemoving(entry)}>
                  {entry.archive === 'deleting' ? (zh ? '继续删除' : 'Resume deletion') : (zh ? '删除归档' : 'Delete archive')}
                </Button>}
            </div>}
            {verifyError === entry.id && <p role="alert">{zh ? '校验请求失败，请重试。' : 'Verification failed. Try again.'}</p>}
          </div>
        </details>)}
      </>}
    {!failed && (page > 1 || result?.more) && <div className="flex flex-wrap items-center gap-2">
      <Button disabled={page === 1} onClick={() => navigate(page - 1)}>{zh ? '上一页' : 'Previous'}</Button>
      <span>{page}</span>
      <Button disabled={!result?.more} onClick={() => navigate(page + 1)}>{zh ? '下一页' : 'Next'}</Button>
    </div>}
    <ConfirmDialog open={!!unlocking} destructive loading={!!checking}
      title={zh ? '解除备份锁定？' : 'Unlock backup?'}
      message={zh ? `解除锁定后，备份 ${unlocking?.name || unlocking?.id} 可以被手动删除或按保留策略清理。此操作不会立即删除文件。`
        : `Backup ${unlocking?.name || unlocking?.id} will be eligible for manual deletion and policy cleanup. Unlocking does not delete files.`}
      confirmLabel={zh ? '确认解锁' : 'Unlock'} cancelLabel={zh ? '取消' : 'Cancel'}
      onConfirm={() => unlocking && void apply(unlocking, 'lock')} onCancel={() => setUnlocking(undefined)} />
    <ConfirmDialog open={!!removing} destructive loading={!!checking}
      title={zh ? '删除归档' : 'Delete archive'}
      message={zh ? `将永久删除源端归档 ${removing?.id} 及其校验文件。操作记录和已导入的副本会保留。`
        : `Permanently delete source archive ${removing?.id} and its receipt? History and imported copies will remain.`}
      confirmLabel={zh ? '删除' : 'Delete'} cancelLabel={zh ? '取消' : 'Cancel'}
      onConfirm={() => removing && void apply(removing, 'delete')} onCancel={() => setRemoving(undefined)} />
  </details>;
}
