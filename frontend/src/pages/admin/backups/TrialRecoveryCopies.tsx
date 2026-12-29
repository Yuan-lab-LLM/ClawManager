import { useEffect, useState } from 'react';
import { Button, MessageBar, MessageBarBody } from '@fluentui/react-components';
import { isAxiosError } from 'axios';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';

type PickVersion = { backup_id: string; version: string; size: number; revision: string };
type Page = { items: (PickVersion & { uploaded_ms: number })[]; next: string };
const button = 'max-md:!min-h-11';

export default function TrialRecoveryCopies({ available, disabled, onBusy, onImport }: {
  available: boolean; disabled: boolean; onBusy: (busy: boolean) => void; onImport: (pick: PickVersion) => Promise<void>;
}) {
  const { locale } = useI18n();
  const t = (zh: string, en: string) => locale.startsWith('zh') ? zh : en;
  const [cursors, setCursors] = useState<string[]>(['']);
  const [page, setPage] = useState<Page>();
  const [pending, setPending] = useState('');
  const [problem, setProblem] = useState('');
  const errors: Record<string, string> = {
    listing: t('无法读取异地备份，请检查连接和读取权限。', 'Cannot list backups. Check connection and access.'),
    stale: t('连接配置已变更，请重新读取备份。', 'Connection changed. Reload backups.'),
    version_unavailable: t('无法读取该版本，请检查权限或选择其他版本。', 'Cannot read this version. Check permissions or select another version.'),
    invalid_trial_artifact_package: t('交付包损坏或与当前环境不匹配。', 'Package damaged or incompatible with this environment.'),
    trial_artifact_import_conflict: t('本地已存在同名但内容不同的备份。', 'A different local backup has the same ID.'),
    unknown: t('无法确认导入结果，请检查已导入备份。', 'Import could not be confirmed. Check imported backups.'),
  };
  useEffect(() => {
    const ctl = new AbortController();
    api.get<Page>('/admin/system-backup/trial/offsite/backups', {
      params: { before: cursors[cursors.length - 1] || undefined }, timeout: 30000, signal: ctl.signal,
    }).then(({ data }) => { if (!ctl.signal.aborted) setPage(data); })
      .catch(() => { if (!ctl.signal.aborted) setProblem('listing'); });
    return () => ctl.abort();
  }, [cursors]);

  function navigate(stack: string[]) {
    setProblem('');
    setPage(undefined);
    setCursors(stack);
  }

  async function select({ backup_id, version, size, revision }: PickVersion) {
    if (pending || disabled || !available) return;
    setPending(backup_id + version);
    setProblem('');
    onBusy(true);
    try {
      await onImport({ backup_id, version, size, revision });
    } catch (err) {
      setProblem(isAxiosError(err) ? err.response?.data?.code || 'unknown' : 'unknown');
    } finally {
      onBusy(false);
      setPending('');
    }
  }

  function action(row: PickVersion) {
    return <Button type="button" className={button} disabledFocusable={!available || disabled || !!pending}
      onClick={() => void select(row)}>{pending === row.backup_id + row.version ? t('导入并预检中…', 'Importing and checking…')
        : t('导入并预检', 'Import and check')}</Button>;
  }

  return <div className="min-w-0 space-y-2">
    {problem && <MessageBar intent="error" layout="multiline"><MessageBarBody>{errors[problem] || errors.unknown}</MessageBarBody></MessageBar>}
    {!problem && !page && <p role="status">{t('正在读取异地备份…', 'Loading offsite backups…')}</p>}
    {page && (page.items.length === 0 ? <p role="status">{t('当前备份源还没有可导入的副本。', 'No copies found for this source.')}</p> : <>
      <p className="text-[var(--cm-muted)]">{available ? t('导入后自动预检，恢复需另行确认。', 'Import runs preflight. Restoring requires separate confirmation.')
        : t('请先完成恢复环境准备。', 'Prepare the recovery environment before importing.')}</p>
      <ul className="divide-y divide-[var(--cm-border-subtle)] lg:hidden">
        {page.items.map(row => <li key={row.backup_id + row.version} className="min-w-0 space-y-1 py-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-semibold">{new Date(row.uploaded_ms).toLocaleString(locale)}</span>
            {action(row)}
          </div>
          <p className="break-all">{t('备份 ID', 'Backup ID')} {row.backup_id}</p>
          <div className="flex gap-3 text-[var(--cm-muted)]">
            <span className="min-w-0 truncate" title={row.version}>{t('版本', 'Version')} {row.version}</span>
            <span className="shrink-0">{row.size.toLocaleString(locale)} B</span>
          </div>
        </li>)}
      </ul>
      <div className="hidden overflow-x-auto lg:block">
        <table className="w-full whitespace-nowrap text-left" aria-labelledby="offsite-title">
          <thead><tr>{[t('上传时间', 'Uploaded'), t('备份 ID', 'Backup ID'), t('版本', 'Version'), t('大小', 'Size'), t('操作', 'Action')].map(h =>
            <th key={h} className="py-2 pr-4 font-semibold">{h}</th>)}</tr></thead>
          <tbody>{page.items.map(row => <tr key={row.backup_id + row.version} className="border-t border-[var(--cm-border-subtle)]">
            <td className="py-2 pr-4">{new Date(row.uploaded_ms).toLocaleString(locale)}</td>
            <td className="pr-4">{row.backup_id}</td>
            <td className="pr-4"><span className="block max-w-36 truncate" title={row.version}>{row.version}</span></td>
            <td className="pr-4">{row.size.toLocaleString(locale)} B</td>
            <td>{action(row)}</td>
          </tr>)}</tbody>
        </table>
      </div>
    </>)}
    <div className="flex flex-wrap items-center gap-2">
      <Button type="button" className={button} disabledFocusable={!!pending || (!page && !problem)} onClick={() => navigate([''])}>
        {problem ? t('重新读取', 'Reload') : t('查询最新备份', 'Check for new backups')}
      </Button>
      {(cursors.length > 1 || page?.next) && <>
        <Button type="button" className={button} disabledFocusable={!!pending || cursors.length === 1}
          onClick={() => navigate(cursors.slice(0, -1))}>{t('上一页', 'Previous')}</Button>
        <span aria-live="polite">{cursors.length}</span>
        <Button type="button" className={button} disabledFocusable={!!pending || !page?.next}
          onClick={() => page?.next && navigate([...cursors, page.next])}>{t('下一页', 'Next')}</Button>
      </>}
    </div>
  </div>;
}
