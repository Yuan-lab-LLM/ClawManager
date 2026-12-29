import { useEffect, useRef, useState } from 'react';
import { Button } from '@fluentui/react-components';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';
import type { SwitchTarget } from './archiveStep';
import TrialArchiveResume from './TrialArchiveResume';
import { isAxiosError } from 'axios';
import ConfirmDialog from '../../../components/ConfirmDialog';
import { downloadTrialJson } from './trialRestoreHandoff';
import { size } from './trialBytes';

type Archive = {
  revision: string;
  restore_run_id: string;
  backup_id: string;
  ciphertext_sha256?: string;
  archived_ms: number;
  stats_pending?: boolean;
  cleanup_token?: string;
  cleanup_hold?: 'reserved' | 'registration' | 'latest' | 'missing' | 'pending' | 'submitted';
  workspace_bytes: number;
  skills_bytes: number;
  database_bytes: number;
};
type Cleanup = {
  restore_run_id?: string;
  job_uid?: string;
  state: 'unregistered' | 'unavailable' | 'ready' | 'running' | 'complete' | 'failed';
};
type Inventory = { cleanup?: Cleanup; revision: string; resume_run?: string; items: Archive[]; captured_ms: number };
type Props = {
  revision: string;
  disabled: boolean;
  onSwitch: (target: SwitchTarget) => void;
  onSelect: (id: string, digest: string) => Promise<void>;
};

const perPage = 5;
export default function TrialArchives({ revision, disabled, onSelect, onSwitch }: Props) {
  const { locale } = useI18n();
  const t = (cn: string, en: string) => locale.startsWith('zh') ? cn : en;
  const date = (ms: number) => new Date(ms).toLocaleString(locale, { timeZone: 'Asia/Shanghai', hourCycle: 'h23' });
  const [open, setOpen] = useState(false);
  const [data, setData] = useState<Inventory>();
  const [error, setError] = useState(false);
  const [retry, setRetry] = useState(0);
  const [page, setPage] = useState(1);
  const [preview, setPreview] = useState(false);
  const [failed, setFailed] = useState(false);

  const [confirm, setConfirm] = useState<Archive>();
  const [submitting, setSubmitting] = useState(false);
  const [notice, setNotice] = useState('');
  const sending = useRef(false);

  function registration(a: Archive) {
    downloadTrialJson('archive-cleanup-' + a.revision + '.json', {
      operation: 'cleanup-archive', revision: data?.revision, archive_revision: a.revision,
      restore_run_id: a.restore_run_id, backup_id: a.backup_id, archived_ms: a.archived_ms,
      ciphertext_sha256: a.ciphertext_sha256,
    });
  }

  async function submit(a: Archive) {
    const job = data?.cleanup;
    if (sending.current || disabled || !a.cleanup_token || !job?.job_uid || job.state !== 'ready'
      || job.restore_run_id !== a.restore_run_id || !data?.items.includes(a)) return;
    sending.current = true;
    setSubmitting(true);
    setNotice('');
    try {
      const result = await api.post<Cleanup>('/admin/system-backup/trial/archives/' + a.restore_run_id + '/cleanup',
        { token: a.cleanup_token, job_uid: job.job_uid, confirm_deletion: true }, { timeout: 0 });
      if (result.data.job_uid !== job.job_uid || result.data.restore_run_id !== job.restore_run_id) throw Error();
    } catch (err) {
      const response = isAxiosError(err) ? err.response : undefined;
      setNotice(response?.data?.code === 'archive_copy_changed'
        ? t('原备份校验未通过，未启动清理。请检查导入副本。', 'Original backup verification failed. Cleanup did not start. Check the imported copy.')
        : response && response.status >= 400 && response.status < 500
          ? t('清理请求未通过，请重新核对归档和任务状态。', 'Request rejected. Review the archive and job status again.')
          : t('未收到清理确认，请先核对任务状态。系统不会自动重提。', 'No confirmation received. Check job status first. The request will not be resubmitted automatically.'));
    } finally {
      setConfirm(undefined);
      setData(undefined);
      setRetry(n => n + 1);
      setSubmitting(false);
      sending.current = false;
    }
  }

  useEffect(() => {
    if (!open || submitting) return;
    let timer: number | undefined;
    let active: AbortController | undefined;
    async function load() {
      window.clearTimeout(timer);
      active?.abort();
      const controller = new AbortController();
      active = controller;
      try {
        const response = await api.get<Inventory>('/admin/system-backup/trial/archives', { signal: controller.signal, timeout: 15000 });
        if (controller.signal.aborted) return;
        setData(response.data);
        setConfirm(previous => previous && response.data.items.find(a => a.restore_run_id === previous.restore_run_id
          && a.cleanup_token === previous.cleanup_token && response.data.cleanup?.state === 'ready'));
        if (response.data.cleanup?.state === 'running') timer = window.setTimeout(load, 3000);
        if (['complete', 'running', 'failed'].includes(response.data.cleanup?.state ?? '')) setNotice('');
        setError(false);
      } catch {
        if (controller.signal.aborted) return;
        setConfirm(undefined);
        setError(true);
        setData(undefined);
      }
    }
    void load();
    window.addEventListener('focus', load);
    window.addEventListener('online', load);
    return () => {
      window.clearTimeout(timer);
      active?.abort();
      window.removeEventListener('focus', load);
      window.removeEventListener('online', load);
    };
  }, [open, revision, retry, submitting]);

  const pages = Math.max(1, Math.ceil((data?.items.length ?? 0) / perPage));
  const current = Math.min(page, pages);
  const measured = data?.items.filter(a => !a.stats_pending) ?? [];
  const total = measured.reduce((n, a) => n + a.workspace_bytes + a.skills_bytes, 0);
  const pending = (data?.items.length ?? 0) - measured.length;
  const reasons = {
    registration: t('无法核对任务登记', 'Registration unavailable'),
    reserved: t('已登记切换任务', 'Registered for switching'),
    latest: t('最近一次归档', 'Latest archive'),
    missing: t('缺少匹配的原备份', 'No matching backup'),
    pending: t('用量待统计', 'Usage pending'),
    submitted: t('清理任务已提交', 'Cleanup already submitted'),
  };
  const job = data?.cleanup;
  const target = data?.items.find(a => a.restore_run_id === job?.restore_run_id)?.revision;
  const blocked = submitting || job?.state === 'running' || job?.state === 'failed' || job?.state === 'unavailable';
  const candidates = preview ? measured.filter(a => a.cleanup_token) : [];
  const volumeBytes = candidates.reduce((n, a) => n + a.workspace_bytes + a.skills_bytes, 0);
  const dbBytes = candidates.reduce((n, a) => n + a.database_bytes, 0);
  return <details className="app-panel min-w-0 p-4 text-sm" onToggle={event => {
    setOpen(event.currentTarget.open);
    if (!event.currentTarget.open) { setData(undefined); setError(false); setFailed(false); setPreview(false); setConfirm(undefined); }
  }}>
    <summary className="cursor-pointer font-semibold">{t('环境归档', 'Archived environments')}</summary>
    <div className="mt-3 space-y-3">
      {notice && <p role="alert">{notice}</p>}
      {error ? <div role="alert" className="flex flex-wrap items-center gap-2">
        {t('无法读取归档清单。', 'Could not load the archive inventory.')}
        <Button onClick={() => { setError(false); setRetry(n => n + 1); }}>{t('重试', 'Retry')}</Button>
      </div> : !data ? <p role="status">{t('正在读取归档…', 'Loading archives…')}</p>
        : <>
          {job && job.state !== 'unregistered' && job.state !== 'ready' && <p role="status" className="break-words">
            {target && <strong>{target} · </strong>}
            {job.state === 'running' ? t('正在清理归档，请勿重复操作。', 'Archive cleanup in progress.')
              : job.state === 'failed' ? t('清理未完成，部分数据可能已移除。请联系平台管理员核对旧库和存储卷。', 'Cleanup incomplete. Some data may have been removed. Ask the administrator to check the database and volumes.')
                : job.state === 'complete' ? t('清理任务已完成。归档清单以平台最新盘点为准。', 'Cleanup job completed. The inventory reflects the latest platform survey.')
                  : t('无法确认清理任务状态。请联系平台管理员核对。', 'Cleanup status unavailable. Contact the administrator.')}
          </p>}
          {!data.items.length ? <p>{t('暂无环境归档。', 'No archived environments.')}</p> : <>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-semibold">{t(`共 ${data.items.length} 个环境`, `${data.items.length} archived`)}
              {measured.length > 0 && t(` · 已统计卷占用 ${size(total)}`, ` · Measured volume usage ${size(total)}`)}
              {pending > 0 && t(` · ${pending} 个待统计`, ` · ${pending} pending`)}
            </span>
            {measured.length > 0 && <span className="text-[var(--cm-muted)]">{t('统计于', 'Measured')} {date(data.captured_ms)} (UTC+8)</span>}
            <Button aria-expanded={preview} onClick={() => { setPreview(!preview); setPage(1); }}>
              {preview ? t('收起清理预览', 'Hide cleanup preview') : t('预览归档清理', 'Preview archive cleanup')}
            </Button>
          </div>
          {preview && <div role="status" className="space-y-1">
            <p className="font-semibold">{t(`可复核 ${candidates.length} 个 · 卷占用 ${size(volumeBytes)} · 数据库约 ${size(dbBytes)}`,
              `${candidates.length} for review · Volume usage ${size(volumeBytes)} · Database estimate ${size(dbBytes)}`)}</p>
            <p>{t('预览不会删除数据。清理后将丢失备份后在该环境中保存的更改，原备份仍保留。', 'Previewing changes nothing. Cleanup removes later changes in this environment and keeps the original backup.')}</p>
          </div>}
          <p className="text-[var(--cm-muted)]">{t('原备份只包含备份时的数据。', 'The original backup contains only data saved by the backup date.')}</p>
          {failed && <p role="alert">{t('无法选择原备份，请检查当前环境。', 'Could not select the original backup. Check the current environment.')}</p>}
          <ul>
            {data.items.slice((current - 1) * perPage, current * perPage).map(a =>
              <li key={a.restore_run_id} className="flex flex-wrap items-center justify-between gap-3 border-t border-[var(--cm-border)] py-3">
                <div className="min-w-0 space-y-1">
                  <div className="flex flex-wrap items-center gap-x-3">
                    <strong className="break-all">{a.revision}</strong>
                    <span>{t('归档于', 'Archived')} {date(a.archived_ms)} (UTC+8)</span>
                  </div>
                  <p className="break-all">{t('备份 ID', 'Backup ID')} {a.backup_id}</p>
                  {preview && <p className="font-semibold">{a.cleanup_token ? t('可复核', 'For review') : a.cleanup_hold === 'submitted'
                    ? reasons.submitted : t('保留 · ', 'Keep · ') + reasons[a.cleanup_hold ?? 'registration']}</p>}
                  {a.stats_pending ? <span className="text-[var(--cm-muted)]">{t('用量待统计', 'Usage pending')}</span>
                    : <div className="flex flex-wrap gap-x-4 text-[var(--cm-muted)]">
                    <span>{t('工作区卷', 'Workspace volume')} {size(a.workspace_bytes)}</span>
                    <span>{t('技能库卷', 'Skill Hub volume')} {size(a.skills_bytes)}</span>
                    <span>{t('数据库约', 'Database estimate')} {size(a.database_bytes)}</span>
                  </div>}
                </div>
                {preview && a.cleanup_token && (job?.state === 'ready' && job.restore_run_id === a.restore_run_id && job.job_uid
                  ? <Button className="max-md:!min-h-11" disabled={disabled || blocked}
                    onClick={() => setConfirm(a)}>{t('清理此归档', 'Clean up this archive')}</Button>
                  : <Button className="max-md:!min-h-11" onClick={() => registration(a)}>
                    {t('下载清理登记信息', 'Download cleanup request')}</Button>)}
                {a.ciphertext_sha256 ? <Button className="max-md:!min-h-11" disabled={disabled || blocked}
                  aria-label={t('恢复备份时的数据（先预检）', 'Restore backup data (check first)') + ' ' + a.revision}
                  onClick={() => {
                    if (!a.ciphertext_sha256) return;
                    setFailed(false);
                    void onSelect(a.backup_id, a.ciphertext_sha256).catch(() => setFailed(true));
                  }}>{t('恢复备份时的数据（先预检）', 'Restore backup data (check first)')}</Button>
                  : <span className="text-[var(--cm-muted)]">{t('未找到匹配的原备份', 'No matching original backup')}</span>}
                {data.resume_run === a.restore_run_id ? <TrialArchiveResume onSwitch={onSwitch} run={a.restore_run_id} name={a.revision}
                  available={!!a.ciphertext_sha256} disabled={disabled || blocked} />
                  : <span className="w-full text-[var(--cm-muted)]">{t('此环境尚未登记归档恢复任务', 'No environment switch job registered')}</span>}
              </li>)}
          </ul>
          {pages > 1 && <div className="flex flex-wrap items-center justify-end gap-2">
            <span aria-live="polite">{current} / {pages}</span>
            <Button disabled={current === 1} onClick={() => setPage(current - 1)}>{t('上一页', 'Previous')}</Button>
            <Button disabled={current === pages} onClick={() => setPage(current + 1)}>{t('下一页', 'Next')}</Button>
          </div>}
        </>}</>}
    </div>
    <ConfirmDialog open={!!confirm} destructive loading={submitting}
      title={t('永久清理此归档？', 'Permanently remove this archive?')}
      message={confirm ? t(
        `将永久删除 ${confirm.revision}（${date(confirm.archived_ms)}）的数据库、工作区卷和技能库卷。备份后的更改无法找回。原备份及导入副本会保留。`,
        `Permanently delete the database, workspace and Skill Hub volumes for ${confirm.revision} (${date(confirm.archived_ms)}). Changes after backup cannot be recovered. Original and imported copies will remain.`) : ''}
      confirmLabel={t('确认永久清理', 'Permanently remove')} cancelLabel={t('取消', 'Cancel')}
      onConfirm={() => confirm && void submit(confirm)} onCancel={() => setConfirm(undefined)} />
  </details>;
}
