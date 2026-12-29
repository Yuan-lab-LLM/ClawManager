import { useEffect, useRef, useState } from 'react';
import { Badge, Button, Dialog, DialogActions, DialogBody, DialogContent, DialogSurface, DialogTitle, DialogTrigger, Input, MessageBar, MessageBarBody } from '@fluentui/react-components';
import { Search20Regular, Dismiss16Regular } from '@fluentui/react-icons';
import { isAxiosError } from 'axios';
import ConfirmDialog from '../../../components/ConfirmDialog';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';
import { size } from './trialBytes';

type Copy = {
  id: string; receipt_ms?: number; bytes?: number; lite: boolean;
  ciphertext_sha256?: string; revision?: string; protected?: boolean; archives?: number;
  state: 'pending' | 'verified' | 'incomplete' | 'changed'; checked_ms?: number;
};
type Inventory = {
  items: Copy[]; total: number; matched: number; verified: number; issues: number;
  page: number; bytes: number; can_delete: boolean; archive_protection_unknown?: boolean;
  capacity?: { available_bytes: number; total_bytes: number; used_pct?: number };
  last_status?: 'running' | 'succeeded' | 'unknown' | 'failed'; last_ms?: number;
};
type Props = {
  revision: string; selected: string; disabled: boolean; canCheck: boolean;
  onBusy: (busy: boolean) => void;
  onChange: (invalidated?: string) => void;
  onHistory: (id?: string) => void;
  onSelect: (id: string, digest: string) => Promise<void>;
};

const url = '/admin/system-backup/trial/imports';
const touch = 'max-md:!min-h-11';
export default function TrialImports({ revision, selected, disabled, canCheck, onBusy, onChange, onHistory, onSelect }: Props) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const t = (cn: string, en: string) => zh ? cn : en;
  const date = (ms?: number) => ms ? new Date(ms).toLocaleString(locale, { timeZone: 'Asia/Shanghai', hourCycle: 'h23' }) : '—';
  const [data, setData] = useState<Inventory>();
  const [error, setError] = useState(false);
  const [retry, setRetry] = useState(0);
  const [page, setPage] = useState(1);
  const [search, setSearch] = useState(false);
  const [q, setQ] = useState('');
  const [filter, setFilter] = useState('');
  const [confirm, setConfirm] = useState<Copy>();
  const [checking, setChecking] = useState('');
  const [deleting, setDeleting] = useState(false);
  const [notice, setNotice] = useState<{ text: string; failed?: boolean }>();
  const opener = useRef<HTMLButtonElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);

  useEffect(() => {
    const controller = new AbortController();
    let pending = false;
    async function load() {
      if (controller.signal.aborted || pending) return;
      pending = true;
      try {
        const response = await api.get<Inventory>(url, { params: { q: q.trim(), filter, page }, signal: controller.signal, timeout: 15000 });
        if (controller.signal.aborted) return;
        setData(response.data);
        setPage(response.data.page);
        setError(false);
      } catch {
        if (!controller.signal.aborted) setError(true);
      } finally { pending = false; }
    }
    const delay = window.setTimeout(load, q ? 220 : 0);
    const timer = window.setInterval(load, 30000);
    window.addEventListener('focus', load);
    window.addEventListener('online', load);
    return () => {
      controller.abort();
      window.clearTimeout(delay);
      window.clearInterval(timer);
      window.removeEventListener('focus', load);
      window.removeEventListener('online', load);
    };
  }, [revision, retry, page, q, filter]);

  function navigate(next: number) {
    setData(undefined);
    setError(false);
    setPage(next);
  }
  function closeSearch() {
    if (q) { setQ(''); navigate(1); }
    setSearch(false);
    requestAnimationFrame(() => opener.current?.focus());
  }
  async function manage(copy: Copy, remove: boolean) {
    if (disabled || !copy.revision) return;
    onBusy(true);
    setNotice(undefined);
    setDeleting(remove);
    if (!remove) setChecking(copy.id);
    const config = { headers: { 'If-Match': '"' + copy.revision + '"' }, timeout: 0 };
    let invalidate = false;
    try {
      if (remove) {
        await api.delete(url + '/' + copy.id, config);
        invalidate = true;
        setNotice({ text: t('已删除恢复端的备份副本。', 'Removed the local copy.') });
      } else {
        const result = await api.post<Copy>(url + '/' + copy.id + '/verify', undefined, config);
        invalidate = result.data.state !== 'verified';
        setNotice(invalidate ? { failed: true, text: t('完整性校验未通过，请核对源端交付包。', 'Integrity check failed. Check the source package.') }
          : { text: t('副本完整性校验通过。', 'Copy integrity verified.') });
      }
    } catch (e) {
      invalidate = true;
      setNotice({ failed: true, text: isAxiosError(e) && e.response?.status === 409
        ? t('副本已变化或受保护，或有任务正在执行。请核对列表后重试。', 'The copy changed, is protected or is busy. Review the list and retry.')
        : t('无法确认操作结果，请检查恢复端和备份存储。', 'Could not confirm the result. Check the restore site and storage.') });
    } finally {
      setChecking('');
      setConfirm(undefined);
      setDeleting(false);
      onBusy(false);
      onChange(invalidate ? copy.id : undefined);
      if (remove || filter) requestAnimationFrame(() => heading.current?.focus());
    }
  }

  const states = { verified: t('校验通过', 'Verified'), pending: t('待校验', 'Unchecked'), incomplete: t('文件不完整', 'Incomplete'), changed: t('校验未通过', 'Check failed') };
  const last = { succeeded: t('成功', 'Succeeded'), running: t('恢复中', 'Running'), unknown: t('结果待确认', 'Unknown'), failed: t('失败', 'Failed') };
  const filters = [['', t('全部', 'All')], ['pending', states.pending], ['verified', states.verified], ['issues', t('异常', 'Issues')]];
  const searchLabel = t('搜索备份 ID', 'Search backup ID');
  const title = t('已导入备份', 'Imported backups');
  const remove = t('删除副本', 'Delete copy');
  const used = data?.capacity?.used_pct;
  const pages = Math.ceil((data?.matched ?? 0) / 10);
  return <section aria-labelledby="imports-title" className="app-panel min-w-0 space-y-3 p-4 text-sm">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h3 ref={heading} tabIndex={-1} id="imports-title" className="text-base font-semibold">{title}</h3>
      <Button className={touch} onClick={() => onHistory()}>{t('查看全部恢复记录', 'View restore history')}</Button>
    </div>
    {data && !error && <>
      <dl className="flex flex-wrap gap-x-8 gap-y-2">
        {[
          [t('副本总数', 'Copies'), data.total + ' · ' + size(data.bytes)],
          [t('校验通过', 'Verified'), data.verified + ' / ' + data.total],
          [t('可用空间 / 总空间', 'Available / total'), data.capacity ? size(data.capacity.available_bytes) + ' / ' + size(data.capacity.total_bytes) : '—'],
          [t('最近恢复 (UTC+8)', 'Last restore (UTC+8)'), data.last_status ? last[data.last_status] + ' · ' + date(data.last_ms) : t('暂无记录', 'No restores')],
        ].map(([name, value]) => <div key={name}><dt className="text-[var(--cm-muted)]">{name}</dt><dd className="font-semibold tabular-nums">{value}</dd></div>)}
      </dl>
      {data.issues > 0 && <MessageBar intent="warning"><MessageBarBody>{zh ? data.issues + ' 份副本异常，请检查文件完整性。' : 'Copies with issues: ' + data.issues + '. Check file integrity.'}</MessageBarBody></MessageBar>}
      {data.archive_protection_unknown && <MessageBar intent="warning"><MessageBarBody>
        {t('暂时无法核对归档引用，已暂停删除副本。', 'Archive references are unavailable. Copy deletion is paused.')}
      </MessageBarBody></MessageBar>}
      {used !== undefined && used >= 80 && data.capacity?.available_bytes !== 0 && <MessageBar intent="warning"><MessageBarBody>
        {t(`备份卷已使用 ${used}%。导入前请检查剩余空间，必要时扩容。`, `Backup storage is ${used}% full. Check free space before importing and expand if needed.`)}
      </MessageBarBody></MessageBar>}
      {data.capacity?.available_bytes === 0 && <MessageBar intent="warning"><MessageBarBody>{t('备份卷已满，导入前请释放空间。', 'Storage is full. Free space before importing.')}</MessageBarBody></MessageBar>}
    </>}
    <div className="flex flex-wrap items-center gap-2">
      {filters.map(([key, name]) => <Button key={key} className={touch} aria-pressed={key === filter} appearance={key === filter ? 'primary' : 'subtle'}
        onClick={() => { if (filter !== key) { setFilter(key); navigate(1); } }}>{name}</Button>)}
      {search ? <Input autoFocus type="search" className="min-w-0 max-w-full" maxLength={32} aria-label={searchLabel} placeholder={searchLabel}
        value={q} onChange={(_, d) => { setQ(d.value); navigate(1); }} onKeyDown={e => { if (e.key === 'Escape') { e.preventDefault(); closeSearch(); } }}
        contentAfter={<Button appearance="subtle" size="small" aria-label={t('关闭搜索', 'Close search')} icon={<Dismiss16Regular />} onClick={closeSearch} />} />
        : <Button ref={opener} className={touch} appearance="subtle" icon={<Search20Regular />} aria-label={searchLabel} onClick={() => setSearch(true)} />}
    </div>
    {notice && <p role={notice.failed ? 'alert' : 'status'} className={notice.failed ? 'text-[var(--cm-error)]' : 'text-[var(--cm-success)]'}>{notice.text}</p>}
    {error ? <div role="alert" className="flex flex-wrap items-center gap-2">
      {t('无法读取已导入备份。', 'Cannot load imported backups.')}
      <Button className={touch} onClick={() => setRetry(n => n + 1)}>{t('重试', 'Retry')}</Button>
    </div> : !data ? <p role="status">{t('正在读取副本…', 'Loading copies…')}</p>
      : !data.items.length ? <p role="status">{!data.total ? t('尚未导入备份。', 'No imported backups.') : t('没有符合条件的副本。', 'No matching copies.')}</p>
        : <div role="region" aria-label={title} tabIndex={0} className="max-w-full overflow-x-auto">
          <table className="w-full whitespace-nowrap text-start">
            <thead className="text-[var(--cm-muted)]"><tr>{[t('备份 ID', 'Backup ID'), t('完整性', 'Integrity'), t('回执时间 (UTC+8)', 'Receipt time (UTC+8)'), t('大小', 'Size'), t('操作', 'Actions')]
              .map(name => <th key={name} scope="col" className="py-2 pe-4 text-start font-semibold">{name}</th>)}</tr></thead>
            <tbody>{data.items.map(copy => {
              const invalid = copy.state === 'changed' || copy.state === 'incomplete';
              const protection = copy.archives
                ? t(`${copy.archives} 个归档环境使用中`, `Used by archived environments (${copy.archives})`)
                : t('当前恢复使用中', 'Used by current restore');
              return <tr key={copy.id} className="border-t border-[var(--cm-border-subtle)]">
                <td className="py-2 pe-4">
                  <Dialog>
                    <DialogTrigger disableButtonEnhancement>
                      <Button className={touch} appearance="transparent" title={copy.id} aria-label={t('副本详情 ', 'Copy details ') + copy.id}>
                        <span className="font-mono text-[var(--colorBrandForegroundLink)] underline underline-offset-2">{copy.id.slice(0, 8)}…{copy.id.slice(-6)}</span>
                      </Button>
                    </DialogTrigger>
                    <DialogSurface><DialogBody>
                      <DialogTitle>{t('副本详情', 'Copy details')}</DialogTitle>
                      <DialogContent>
                        <dl className="space-y-2 text-sm">
                          {[
                            [t('备份 ID', 'Backup ID'), copy.id],
                            [t('回执时间 (UTC+8)', 'Receipt time (UTC+8)'), date(copy.receipt_ms)],
                            [t('大小', 'Size'), copy.bytes ? size(copy.bytes) : '—'],
                            [t('Lite 工作区文件', 'Lite workspace archive'), !copy.revision ? '—' : copy.lite ? t('包含', 'Included') : t('未包含', 'Not included')],
                            [t('完整性', 'Integrity'), states[copy.state]],
                            [t('上次校验 (UTC+8)', 'Last check (UTC+8)'), date(copy.checked_ms)],
                            ['SHA-256', copy.ciphertext_sha256 || '—'],
                          ].map(([name, value]) => <div key={name}><dt className="text-[var(--cm-muted)]">{name}</dt><dd className="break-all">{value}</dd></div>)}
                        </dl>
                        {copy.protected && <p>{protection}</p>}
                      </DialogContent>
                      <DialogActions><DialogTrigger disableButtonEnhancement><Button>{t('关闭', 'Close')}</Button></DialogTrigger></DialogActions>
                    </DialogBody></DialogSurface>
                  </Dialog>
                  {copy.id === selected && <Badge appearance="outline" color="informative">{t('已选', 'Selected')}</Badge>}
                </td>
                <td className="pe-4"><Badge appearance="outline" color={invalid ? 'danger' : copy.state === 'verified' ? 'success' : 'informative'}>{states[copy.state]}</Badge></td>
                <td className="pe-4 tabular-nums">{date(copy.receipt_ms)}</td>
                <td className="pe-4">{copy.bytes ? size(copy.bytes) : '—'}</td>
                <td><div className="flex items-center gap-2">
                  <Button className={touch} disabled={!canCheck || disabled || invalid || !copy.ciphertext_sha256}
                    onClick={() => {
                      setNotice(undefined);
                      void onSelect(copy.id, copy.ciphertext_sha256!).catch(() => setNotice({ failed: true, text: t('预检失败，请检查恢复环境后重试。', 'Preflight failed. Check the restore site and retry.') }));
                    }}>{t('选择并预检', 'Select and check')}</Button>
                  <Button className={touch} disabledFocusable={disabled || !copy.revision} onClick={() => void manage(copy, false)}>
                    {checking === copy.id ? t('校验中…', 'Verifying…') : copy.checked_ms ? t('重新校验', 'Recheck') : t('校验', 'Verify')}
                  </Button>
                  <Button appearance="subtle" className={touch} onClick={() => onHistory(copy.id)}>
                    {t('恢复记录', 'History')}
                  </Button>
                  {copy.protected ? <span className="text-[var(--cm-muted)]">{protection}</span>
                    : <Button className={touch} appearance="subtle" disabled={disabled || !data.can_delete || invalid || !copy.revision}
                      onClick={() => setConfirm(copy)}>{remove}</Button>}
                </div></td>
              </tr>;
            })}</tbody>
          </table>
        </div>}
    {!error && data && pages > 1 && <div className="flex flex-wrap items-center justify-end gap-2">
      <span aria-live="polite">{data.page} / {pages}</span>
      <Button className={touch} disabled={data.page <= 1} onClick={() => navigate(data.page - 1)}>{t('上一页', 'Previous')}</Button>
      <Button className={touch} disabled={data.page >= pages} onClick={() => navigate(data.page + 1)}>{t('下一页', 'Next')}</Button>
    </div>}
    <ConfirmDialog open={!!confirm} destructive title={remove} loading={deleting}
      message={zh ? '永久删除恢复端副本 ' + confirm?.id + '？源端备份和已恢复的数据会保留。' : 'Permanently delete local copy ' + confirm?.id + '? The source backup and restored data will be kept.'}
      confirmLabel={remove} cancelLabel={t('取消', 'Cancel')} onCancel={() => setConfirm(undefined)}
      onConfirm={() => confirm && void manage(confirm, true)} />
  </section>;
}
