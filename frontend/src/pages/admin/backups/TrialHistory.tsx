import { useEffect, useState } from 'react';
import { Button } from '@fluentui/react-components';
import ConfirmDialog from '../../../components/ConfirmDialog';
import api from '../../../services/api';
import { useI18n } from '../../../contexts/I18nContext';
import TrialBackupDetails from './TrialBackupDetails';

export type Entry = {
  name?: string; notes?: string; deleted_by?: number; retryable?: boolean; retry_of?: string;
  id: string; kind: string; status: string; started_ms: number; finished_ms?: number;
  stage: string; error?: string; actor_id: number; archive_bytes?: number;
  backup_id?: string; backup_mode?: string; ciphertext_sha256?: string;
  progress?: { completed: number; total: number; instance_id?: string };
  counts?: Record<string, number>; archive?: string; readback_verified: boolean;
};
const endpoint = '/admin/system-backup/trial/history';

export default function TrialHistory({ revision, disabled, label, download, onChange, retryRestore }: {
  onChange: (deleted?: string) => void; retryRestore: (entry: Entry) => Promise<void>;
  revision: string; disabled: boolean; label: (key: string) => string; download: (entry: Entry) => void;
}) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const [open, setOpen] = useState(false);
  const [page, setPage] = useState(1);
  const [retry, setRetry] = useState(0);
  const [result, setResult] = useState<{ items: Entry[]; more: boolean }>();
  const [failed, setFailed] = useState(false);
  const [checking, setChecking] = useState('');
  const [verifyError, setVerifyError] = useState('');
  const [removing, setRemoving] = useState<Entry>();
  const [error, setError] = useState('');
  const [editing, setEditing] = useState<Entry>();
  const names: Record<string, string> = zh ? {
    deleted: '归档已删除', deleting: '删除未完成', backup: '备份', restore: '恢复', unknown: '状态待确认', present: '文件存在', changed: '归档校验异常',
    unavailable: '归档不可用', verified: '归档校验通过',
  } : {
    deleted: 'Archive deleted', deleting: 'Deletion incomplete', backup: 'Backup', restore: 'Restore', unknown: 'Status unknown', present: 'Files present', changed: 'Archive mismatch',
    unavailable: 'Archive unavailable', verified: 'Archive verified',
  };

  useEffect(() => {
    if (!open) return;
    const controller = new AbortController();
    api.get<{ items: Entry[]; more: boolean }>(endpoint, { params: { page }, signal: controller.signal })
      .then(({ data }) => { if (!controller.signal.aborted) { setResult(data); setFailed(false); } })
      .catch(() => { if (!controller.signal.aborted) setFailed(true); });
    return () => controller.abort();
  }, [open, revision, page, retry]);

  async function verify(id: string) {
    setChecking(id);
    setVerifyError('');
    try {
      const { data } = await api.post<Entry>(endpoint + '/' + id + '/verify', undefined, { timeout: 0 });
      setResult((prev) => prev && { ...prev, items: prev.items.map(item => item.id === id ? data : item) });
    } catch { setVerifyError(id); }
    finally { setChecking(''); }
  }
  async function apply(entry: Entry, action: 'delete' | 'save' | 'retry') {
    setChecking(entry.id);
    setError('');
    const url = endpoint + '/' + entry.id;
    try {
      if (action === 'delete') {
        await api.delete(url, { headers: { 'If-Match': '"' + entry.ciphertext_sha256 + '"' }, timeout: 0 });
        onChange(entry.id);
      } else if (action === 'save') {
        await api.put(url, { name: entry.name ?? '', notes: entry.notes ?? '' });
        setEditing(undefined);
      } else if (entry.kind === 'backup') {
        await api.post(url + '/retry');
        navigate(1);
        onChange();
      } else {
        await retryRestore(entry);
      }
    } catch { setError(entry.id); }
    finally {
      setChecking('');
      setRemoving(undefined);
      setRetry(v => v + 1);
    }
  }

  function navigate(next: number) { setResult(undefined); setPage(next); }
  return <details className="app-panel min-w-0 space-y-3 p-4 text-sm" onToggle={event => {
    if (event.target === event.currentTarget) setOpen(event.currentTarget.open);
  }}>
    <summary className="cursor-pointer font-semibold">{zh ? '备份与恢复记录' : 'Backup and restore history'}</summary>
    {!open ? null : failed ? <div role="alert">{zh ? '记录读取失败' : 'History unavailable'}
      <Button onClick={() => { setFailed(false); setRetry(retry + 1); }}>{zh ? '重试' : 'Retry'}</Button></div>
      : !result ? <p role="status">{zh ? '正在读取…' : 'Loading…'}</p>
      : <>
        {result.items.length === 0 && <p>{zh ? '暂无记录' : 'No records'}</p>}
        {result.items.map(entry => <details key={entry.id} className="border-t border-[var(--cm-border-subtle)] pt-2">
          <summary className="cursor-pointer break-words py-2">
            {entry.name && <strong>{entry.name} · </strong>}
            {new Date(entry.started_ms).toLocaleString(locale)} · {names[entry.kind] ?? label(entry.kind)} · {names[entry.status] ?? label(entry.status)}
            {entry.archive && <span role="status"> · {names[entry.archive]}</span>}
          </summary>
          <div className="space-y-2 break-words pb-2">
            {entry.notes && <p className="whitespace-pre-wrap">{entry.notes}</p>}
            {entry.deleted_by && <p>{zh ? '删除人' : 'Deleted by'} #{entry.deleted_by}</p>}
            {entry.retry_of && <p className="break-all">{zh ? '原任务' : 'Original task'} {entry.retry_of}</p>}
            {editing?.id === entry.id ? <form className="grid gap-2" onSubmit={event => {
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
            </form> : entry.finished_ms && <Button disabled={disabled || !!checking} onClick={() => setEditing(entry)}>
              {zh ? '编辑名称和备注' : 'Edit name and notes'}</Button>}
            {entry.retryable && entry.status === 'failed' && <Button disabled={disabled || !!checking}
              onClick={() => void apply(entry, 'retry')}>{entry.kind === 'backup'
                ? (zh ? '按原范围重新备份' : 'Retry with original scope')
                : (zh ? '重新检查并准备恢复' : 'Recheck before retrying restore')}</Button>}
            {error === entry.id && <p role="alert">{zh ? '操作失败，请核对环境和归档后重试。' : 'Action failed. Check the environment and archive before retrying.'}</p>}
            <p>{zh ? '操作人' : 'Operator'} #{entry.actor_id} · {label(entry.stage)}
              {entry.finished_ms && ' · ' + ((entry.finished_ms - entry.started_ms) / 1000).toFixed(1) + ' s'}
              {!!entry.archive_bytes && ' · ' + entry.archive_bytes.toLocaleString(locale) + ' B'}</p>
            <p className="break-all">{zh ? '任务 ID' : 'Task ID'} {entry.id}</p>
            {entry.backup_id && <p className="break-all">{zh ? '备份 ID' : 'Backup ID'} {entry.backup_id}</p>}
            {entry.ciphertext_sha256 && <p className="break-all">SHA-256 {entry.ciphertext_sha256}</p>}
            {!!entry.progress?.total && <p>{zh ? '已处理工作区' : 'Workspaces processed'} {entry.progress.completed} / {entry.progress.total}
              {entry.progress.instance_id && ' · #' + entry.progress.instance_id}</p>}
            {entry.error && <p className="text-[var(--cm-error)]">{label(entry.error)}</p>}
            {entry.counts && <TrialBackupDetails counts={entry.counts} restored={entry.kind === 'restore'} summaryClassName="cursor-pointer py-2" />}
            {entry.archive && entry.archive !== 'deleted' && <div className="flex flex-wrap gap-2">
              <Button className="max-md:!min-h-11" disabled={disabled || !!checking} onClick={() => void verify(entry.id)}>
                {checking === entry.id ? (zh ? '正在校验…' : 'Verifying…') : (zh ? '校验归档' : 'Verify archive')}
              </Button>
              <Button className="max-md:!min-h-11" disabled={disabled || !!checking || !['present', 'verified'].includes(entry.archive)}
                onClick={() => download(entry)}>{zh ? '重新下载' : 'Download again'}</Button>
              {entry.ciphertext_sha256 && ['verified', 'present', 'deleting'].includes(entry.archive) &&
                <Button disabled={disabled || !!checking} onClick={() => setRemoving(entry)}>
                  {entry.archive === 'deleting' ? (zh ? '继续删除' : 'Resume deletion') : (zh ? '删除归档' : 'Delete archive')}
                </Button>}
            </div>}
            {verifyError === entry.id && <p role="alert">{zh ? '校验请求失败，请重试。' : 'Verification failed. Try again.'}</p>}
          </div>
        </details>)}
      </>}
    {(page > 1 || result?.more) && <div className="flex flex-wrap items-center gap-2">
      <Button disabled={page === 1} onClick={() => navigate(page - 1)}>{zh ? '上一页' : 'Previous'}</Button>
      <span>{page}</span>
      <Button disabled={!result?.more} onClick={() => navigate(page + 1)}>{zh ? '下一页' : 'Next'}</Button>
    </div>}
    <ConfirmDialog open={!!removing} destructive loading={!!checking}
      title={zh ? '删除归档' : 'Delete archive'}
      message={zh ? `将永久删除源端归档 ${removing?.id} 及其校验文件。操作记录和已导入的副本会保留。`
        : `Permanently delete source archive ${removing?.id} and its receipt? History and imported copies will remain.`}
      confirmLabel={zh ? '删除' : 'Delete'} cancelLabel={zh ? '取消' : 'Cancel'}
      onConfirm={() => removing && void apply(removing, 'delete')} onCancel={() => setRemoving(undefined)} />
  </details>;
}
