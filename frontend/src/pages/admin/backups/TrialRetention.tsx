import { useEffect, useRef, useState } from 'react';
import { Button, Checkbox, Field, Input, MessageBar, MessageBarBody, ProgressBar, Radio, RadioGroup } from '@fluentui/react-components';
import { isAxiosError } from 'axios';
import ConfirmDialog from '../../../components/ConfirmDialog';
import { useI18n } from '../../../contexts/I18nContext';
import { size } from './trialBytes';
import api from '../../../services/api';

type Scope = 'scheduled' | 'manual' | 'all';

type Policy = {
  scope: Scope;
  revision: string;
  keep_count: number;
  keep_days: number;
  archive_bytes: number | null;
  warning_pct: number;
  automatic: boolean;
  stale?: boolean;
  capacity: { total_bytes: number; available_bytes: number; used_pct: number } | null;
  last_ms?: number;
  last_count: number;
  last_result?: string;
};

type Preview = {
  kept_full: number;
  kept_partial: number;
  unknown_count: number;
  locked_count: number;
  recent_count: number;
  count: number;
  bytes: number;
  items: { backup_coverage: 'full' | 'partial'; scheduled: boolean; id: string; started_ms: number; name?: string; bytes: number }[];
  more: boolean;
  token: string;
};

const url = '/admin/system-backup/trial/retention';
const touch = 'max-md:!min-h-11';

export default function TrialRetention({ revision, disabled, onCleanup }: {
  revision: string; disabled: boolean; onCleanup: () => void;
}) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const [policy, setPolicy] = useState<Policy>();
  const [draft, setDraft] = useState<{ scope: Scope; days: string; keep: string; warning: string; automatic: boolean }>();
  const [snapshot, setPreview] = useState<{ data: Preview; revision: string }>();
  const preview = snapshot?.revision === revision ? snapshot.data : undefined;
  const [busy, setBusy] = useState(false);
  const [confirm, setConfirm] = useState<'automatic' | 'cleanup'>();
  const [failed, setFailed] = useState(false);
  const [error, setError] = useState('');
  const [refresh, setRefresh] = useState(0);
  const [notice, setNotice] = useState('');
  const toggle = useRef<HTMLButtonElement>(null);
  const first = useRef<HTMLInputElement>(null);
  const returnFocus = useRef(false);
  const open = !!draft;
  const cap = policy?.capacity;
  const warning = !!cap && !!policy && cap.used_pct >= policy.warning_pct;
  const valid = (n: string) => /^([1-9]\d?|100)$/.test(n);
  const changed = !policy?.revision || policy.scope !== draft?.scope || !!policy.stale || (policy.keep_days ?? 0) !== Number(draft?.days) || policy.keep_count !== Number(draft?.keep)
    || policy.warning_pct !== Number(draft?.warning) || policy.automatic !== draft?.automatic;
  const limit = zh ? '请输入 1 至 100 的整数' : 'Enter a whole number from 1 to 100';
  const validDays = /^(0|[1-9]\d{0,3})$/.test(draft?.days ?? '') && Number(draft?.days) <= 3650;
  const days = Number(draft?.days);
  const scopes = zh
    ? { scheduled: '仅定时备份', manual: '仅手动备份', all: '全部备份' }
    : { scheduled: 'Scheduled only', manual: 'Manual only', all: 'All backups' };
  const scope = draft?.scope ?? 'scheduled';
  const title = zh ? '保留策略' : 'Retention policy';
  const stale = zh ? '策略或归档已变更，请关闭后重新检查。' : 'Policy or archives changed. Close and reopen to review.';
  const failures: Record<string, string> = zh ? {
    busy: '有任务或下载正在进行，本次清理已跳过。',
    unauthorized: '管理员权限已失效，自动清理已关闭。',
    blocked: '归档校验或删除未完成，已停止清理。请检查备份记录。',
    unavailable: '无法确认清理结果，请检查备份记录。',
  } : {
    busy: 'Cleanup skipped while a task or download was running.',
    unauthorized: 'Admin access expired. Automatic cleanup was disabled.',
    blocked: 'Cleanup stopped during verification or deletion. Check backup history.',
    unavailable: 'Could not confirm cleanup. Check backup history.',
  };

  useEffect(() => {
    if (open) first.current?.focus();
    else if (returnFocus.current) {
      returnFocus.current = false;
      toggle.current?.focus();
    }
  }, [open]);

  useEffect(() => {
    if (open) return;
    const controller = new AbortController();
    let pending = false;
    async function load() {
      if (pending) return;
      pending = true;
      try {
        const { data } = await api.get<Policy>(url, { signal: controller.signal });
        if (!controller.signal.aborted) { setPolicy(data); setFailed(false); }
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
  }, [open, refresh, revision]);

  function close() {
    setDraft(undefined);
    setPreview(undefined);
    setError('');
    returnFocus.current = true;
  }

  async function apply(action: 'save' | 'preview' | 'cleanup') {
    if (busy || !draft || !policy) return;
    setBusy(true);
    setError('');
    setNotice('');
    try {
      const values = { scope: draft.scope, revision: policy.revision, keep_days: days, keep_count: Number(draft.keep) };
      if (action === 'preview') {
        const { data } = await api.post<Preview>(url + '/preview', values);
        setPreview({ data, revision });
      } else if (action === 'save') {
        const { data } = await api.put<Policy>(url, { ...values, warning_pct: Number(draft.warning),
          automatic: draft.automatic, confirm_deletion: confirm === 'automatic' });
        setPolicy(data);
        setPreview(undefined);
        setNotice(zh ? '保留策略已保存，未删除备份。' : 'Policy saved. No backups were deleted.');
      } else if (preview && !changed && confirm === 'cleanup') {
        const { data } = await api.post<{ removed: number }>(url + '/cleanup',
          { token: preview.token, confirm_deletion: true }, { timeout: 0 });
        close();
        setNotice(zh ? `已清理 ${data.removed} 份备份。` : `Removed ${data.removed} ${data.removed === 1 ? 'backup' : 'backups'}.`);
      }
    } catch (err) {
      setPreview(undefined);
      const code = isAxiosError(err) && err.response?.data?.result;
      setError((code && failures[code]) || (isAxiosError(err) && err.response?.status === 409 ? stale
        : zh ? '操作结果未确认，请关闭后重新检查。' : 'Result unconfirmed. Close and reopen to review.'));
    } finally {
      setConfirm(undefined);
      setBusy(false);
      if (action === 'cleanup') onCleanup();
    }
  }

  const count = preview?.items.length ?? 0;
  const manualCount = preview?.items.filter(item => !item.scheduled).length ?? 0;
  const capacityLabel = zh ? '备份存储' : 'Backup storage';
  return <section aria-label={capacityLabel} className="app-panel min-w-0 space-y-3 p-4 text-sm">
    {failed ? <div className="flex flex-wrap items-center gap-3">
      <span role="alert">{zh ? '无法读取存储和保留策略' : 'Storage and retention policy unavailable'}</span>
      <Button className={touch} onClick={() => setRefresh(n => n + 1)}>{zh ? '重试' : 'Retry'}</Button>
    </div> : !policy ? <span role="status">{zh ? '正在读取备份存储…' : 'Loading backup storage…'}</span> : <>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2">
          <h2 className="text-base font-semibold">{capacityLabel}</h2>
          {cap ? <div className="flex min-w-0 flex-wrap items-center gap-2">
            <ProgressBar className="w-28" aria-label={zh ? '已用空间' : 'Storage used'}
              value={cap.used_pct / 100} color={warning ? 'warning' : 'brand'} />
            <span>{zh ? `已用 ${cap.used_pct}%` : `${cap.used_pct}% used`}</span>
            <span className="text-[var(--cm-muted)]">{zh
              ? `可用 ${size(cap.available_bytes)}，共 ${size(cap.total_bytes)}`
              : `${size(cap.available_bytes)} free of ${size(cap.total_bytes)}`}</span>
          </div> : <span role="status">{zh ? '无法获取卷容量' : 'Volume capacity unavailable'}</span>}
          <span className="text-[var(--cm-muted)]">{zh ? '备份文件占用 ' : 'Backup files '}
            {policy.archive_bytes == null ? (zh ? '未知' : 'Unknown') : size(policy.archive_bytes)}</span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-[var(--cm-muted)]">{scopes[policy.scope]} · {policy.automatic && !policy.stale
            ? (zh ? `每类自动保留最近 ${policy.keep_count} 份` : `Keep the latest ${policy.keep_count} per type`)
            : (zh ? '自动清理已关闭' : 'Automatic cleanup off')}
            {policy.keep_days > 0 && (zh ? ` · 至少保存 ${policy.keep_days} 天` : ` · Minimum ${policy.keep_days} days`)}</span>
          <Button ref={toggle} className={touch} aria-expanded={open} disabled={busy}
            onClick={() => {
              if (draft) close();
              else {
                setNotice('');
                setDraft({ scope: policy.scope ?? 'scheduled', days: String(policy.keep_days ?? 0), keep: String(policy.keep_count), warning: String(policy.warning_pct), automatic: policy.automatic && !policy.stale });
              }
            }}>{title}</Button>
        </div>
      </div>
      {warning && <MessageBar intent="warning"><MessageBarBody>{zh
        ? `备份卷使用率已达到 ${policy.warning_pct}% 的预警线。请检查旧备份或扩容。`
        : `Backup storage reached the ${policy.warning_pct}% warning threshold. Review old backups or expand storage.`}
      </MessageBarBody></MessageBar>}
      {policy.stale && <p role="status">{zh ? '环境已变更，请重新确认保留策略。' : 'Environment changed. Review your retention policy.'}</p>}
      {!!policy.last_ms && <p className="text-[var(--cm-muted)]">
        {zh ? '上次清理' : 'Last cleanup'} {new Date(policy.last_ms).toLocaleString(locale)} · {zh ? `已删除 ${policy.last_count} 份` : `${policy.last_count} deleted`}
        {policy.last_result && failures[policy.last_result] && <> · {failures[policy.last_result]}</>}
      </p>}
      {notice && <p role="status">{notice}</p>}
      {draft && <div className="space-y-3 border-t border-[var(--cm-border-subtle)] pt-3"
        onKeyDown={event => { if (event.key === 'Escape' && !busy && !confirm) close(); }}>
        <Field label={zh ? '适用范围' : 'Apply to'}>
          <RadioGroup layout="horizontal" className="flex-wrap" value={scope} disabled={busy}
            onChange={(_, { value }) => {
              if (value !== 'manual' && value !== 'scheduled' && value !== 'all') return;
              setDraft({ ...draft, scope: value, automatic: false });
              setPreview(undefined);
              setNotice('');
              setError('');
            }}>
            {Object.entries(scopes).map(([value, label]) => <Radio key={value} className={touch} value={value} label={label} />)}
          </RadioGroup>
        </Field>
        <div className="flex flex-wrap items-end gap-3">
          <Field className="min-w-0 max-md:w-full" label={zh ? '保留最近几份备份' : 'Backups to keep'}
            validationMessage={valid(draft.keep) ? undefined : limit}>
            <Input ref={first} disabled={busy} className={touch} type="number" min={1} max={100} value={draft.keep}
              onChange={(_, data) => { setPreview(undefined); setNotice(''); setDraft({ ...draft, keep: data.value }); }} />
          </Field>
          <Field className="min-w-0 max-md:w-full" label={zh ? '最短保留天数（0 表示不限）' : 'Minimum days to keep (0 for none)'}
            validationMessage={validDays ? undefined : (zh ? '请输入 0 至 3650 的整数' : 'Enter a whole number from 0 to 3650')}>
            <Input disabled={busy} className={touch} type="number" min={0} max={3650} value={draft.days}
              onChange={(_, data) => { setPreview(undefined); setNotice(''); setDraft({ ...draft, days: data.value }); }} />
          </Field>
          <Field className="min-w-0 max-md:w-full" label={zh ? '使用率预警线（%）' : 'Storage warning (%)'}
            validationMessage={valid(draft.warning) ? undefined : limit}>
            <Input disabled={busy} className={touch} type="number" min={1} max={100} value={draft.warning}
              onChange={(_, data) => { setNotice(''); setDraft({ ...draft, warning: data.value }); }} />
          </Field>
          <Checkbox className={touch} disabled={busy} label={zh ? '范围内备份成功后自动清理' : 'Clean up after a successful backup in this scope'}
            checked={draft.automatic} onChange={(_, data) => { setNotice(''); setDraft({ ...draft, automatic: !!data.checked }); }} />
        </div>
        <p className="text-[var(--cm-muted)]">{scope === 'scheduled'
          ? (zh ? '手动备份不计入保留份数，也不会被清理。' : 'Manual backups are excluded and kept.')
          : scope === 'manual' ? (zh ? '手动备份和手动重试计入保留份数，定时备份不受影响。' : 'Includes manual backups and manual retries. Scheduled backups are kept.')
            : (zh ? '手动和定时备份按时间合并排序。' : 'Manual and scheduled backups are sorted together, newest first.')}
          {scope !== 'scheduled' && (zh ? ' 整站和局部备份分别保留指定份数。' : ' Full and partial backups each keep the specified number.')}
          {' '}{zh ? '每次最多清理 10 份，保留任务记录和已导入的副本。' : 'Up to 10 archives per cleanup. History and imported copies are kept.'}</p>
        <p className="text-[var(--cm-muted)]">
          {zh ? '已锁定的备份单独保留，不占保留份数。' : 'Locked backups are kept separately and do not count toward the limit.'}
          {validDays && days > 0 && (zh ? ` 仅清理超出保留份数且已完成满 ${days} 天的备份。` : ` Only excess backups completed at least ${days} days ago can be removed.`)}
        </p>
        <div className="flex flex-wrap gap-2">
          <Button className={touch} appearance="primary" disabledFocusable={!changed || busy || !validDays || !valid(draft.keep) || !valid(draft.warning)}
            onClick={() => draft.automatic ? setConfirm('automatic') : void apply('save')}>{zh ? '保存策略' : 'Save policy'}</Button>
          <Button className={touch} disabled={busy || !validDays || !valid(draft.keep)} onClick={() => void apply('preview')}>{zh ? '预览清理' : 'Preview cleanup'}</Button>
          <Button className={touch} disabled={busy} onClick={close}>{zh ? '关闭' : 'Close'}</Button>
        </div>
        {error && <p role="alert" className="text-[var(--cm-error)]">{error}</p>}
        {preview && <div className="space-y-2">
          <p role="status">{zh ? `符合范围的备份共 ${preview.count} 份，本次可清理 ${count} 份，预计释放 ${size(preview.bytes)}。`
            : `${preview.count} eligible backups. Remove ${count} to free about ${size(preview.bytes)}.`}</p>
          {(preview.kept_full > 0 || preview.kept_partial > 0) && <p>{zh
            ? `按份数保留整站备份 ${preview.kept_full} 份、局部备份 ${preview.kept_partial} 份。`
            : `Kept by count: ${preview.kept_full} full, ${preview.kept_partial} partial.`}</p>}
          {preview.unknown_count > 0 && <p>{zh ? `${preview.unknown_count} 份旧备份范围不明，跳过清理。`
            : `Older backups with unknown coverage skipped: ${preview.unknown_count}.`}</p>}
          {preview.locked_count > 0 && <p>{zh ? `已锁定 ${preview.locked_count} 份，跳过清理。` : `Locked and excluded: ${preview.locked_count}.`}</p>}
          {preview.recent_count > 0 && <p>{zh ? `另有 ${preview.recent_count} 份未满 ${days} 天，暂不清理。` : `Additional backups protected by the minimum age: ${preview.recent_count}.`}</p>}
          {!count && !preview.unknown_count && !preview.locked_count && !preview.recent_count && <p className="text-[var(--cm-muted)]">{zh
            ? '备份数未超过保留份数，无需清理。' : 'The count is within the retention limit. Nothing to delete.'}</p>}
          {preview.more && <p>{zh ? '本次仅列出最早的 10 份。' : 'Only the 10 oldest are shown.'}</p>}
          {count > 0 && <div className="max-w-full overflow-x-auto rounded border border-[var(--cm-border-subtle)]"
            role="region" aria-label={zh ? '待清理的备份' : 'Backups to delete'} tabIndex={0}>
            <table className="w-full min-w-[46rem] table-fixed whitespace-nowrap text-left">
              <thead className="bg-[var(--cm-subtle)] text-[var(--cm-muted)]">
                <tr><th className="w-48 px-3 py-2 font-semibold">{zh ? '备份时间' : 'Backup time'}</th>
                  <th className="w-28 px-3 py-2 font-semibold">{zh ? '备份方式' : 'Trigger'}</th>
                  <th className="w-24 px-3 py-2 font-semibold">{zh ? '备份范围' : 'Coverage'}</th>
                  <th className="px-3 py-2 font-semibold">{zh ? '名称或备份 ID' : 'Name or backup ID'}</th>
                  <th className="w-28 px-3 py-2 text-right font-semibold">{zh ? '大小' : 'Size'}</th></tr>
              </thead>
              <tbody>{preview.items.map(item => <tr key={item.id} className="border-t border-[var(--cm-border-subtle)]">
                <td className="px-3 py-2">{new Date(item.started_ms).toLocaleString(locale)}</td>
                <td className="px-3 py-2">{item.scheduled ? (zh ? '定时备份' : 'Scheduled') : (zh ? '手动备份' : 'Manual')}</td>
                <td className="px-3 py-2">{item.backup_coverage === 'full' ? (zh ? '整站' : 'Full') : item.backup_coverage === 'partial' ? (zh ? '局部' : 'Partial') : '—'}</td>
                <td className="truncate px-3 py-2" title={[item.name, item.id].filter(Boolean).join(' · ')}>{item.name || item.id}</td>
                <td className="px-3 py-2 text-right">{size(item.bytes)}</td>
              </tr>)}</tbody>
            </table>
          </div>}
          {count > 0 && (changed ? <p>{zh ? '保存策略后重新预览，即可执行清理。' : 'Save the policy and preview again before cleanup.'}</p>
            : <Button className={touch} disabled={busy || disabled} onClick={() => setConfirm('cleanup')}>{zh ? '清理所列备份' : 'Delete listed backups'}</Button>)}
        </div>}
      </div>}
      <ConfirmDialog open={!!confirm} loading={busy} destructive
        title={confirm === 'automatic' ? (zh ? '开启自动清理？' : 'Enable automatic cleanup?')
          : (zh ? `永久删除所列的 ${count} 份备份？` : `Permanently delete ${count} listed ${count === 1 ? 'backup' : 'backups'}?`)}
        message={confirm === 'automatic'
          ? (zh ? `适用范围为「${scopes[scope]}」。范围内的新备份成功后，整站和局部备份各保留最近 ${draft?.keep} 份未锁定备份，永久删除更早${days ? `且已满 ${days} 天` : ''}的未锁定备份，每次最多 10 份。请确认已有独立副本。`
            : `For “${scopes[scope]}”, after each successful backup in scope, keep the latest ${draft?.keep} unlocked backups of each type and permanently delete up to 10 older unlocked backups${days ? ` aged at least ${days} days` : ''}. Verify your independent copies first.`)
          : (zh ? `将永久删除预览中的 ${count} 份备份，其中手动备份 ${manualCount} 份。请确认已有独立副本。` : `Permanently delete ${count} listed ${count === 1 ? 'backup' : 'backups'}, including ${manualCount} manual ${manualCount === 1 ? 'backup' : 'backups'}. Verify independent copies first.`)}
        cancelLabel={zh ? '取消' : 'Cancel'} confirmLabel={confirm === 'automatic' ? (zh ? '确认开启' : 'Enable') : (zh ? '确认删除' : 'Delete')}
        onCancel={() => setConfirm(undefined)} onConfirm={() => void apply(confirm === 'automatic' ? 'save' : 'cleanup')} />
    </>}
  </section>;
}
