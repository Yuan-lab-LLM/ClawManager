import { useEffect, useState } from 'react';
import { Button, Checkbox, Field, Input } from '@fluentui/react-components';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';

type Policy = { keep: number; days: number; automatic: boolean };
type Config = { policy: Policy; revision: string; can_expire: boolean };
type Preview = { preview: string; ids: string[]; bytes: number };
const endpoint = '/admin/system-backup/trial/offsite/retention';
const button = 'max-md:!min-h-11';

export default function TrialOffsiteRetention({ disabled, onSave }: { disabled: boolean; onSave: () => void }) {
  const { locale } = useI18n();
  const t = (zh: string, en: string) => locale.startsWith('zh') ? zh : en;
  const [config, setConfig] = useState<Config>();
  const [preview, setPreview] = useState<Preview>();
  const [policy, setPolicy] = useState<Policy>();
  const [error, setError] = useState(false);
  const [saved, setSaved] = useState(false);
  const [busy, setBusy] = useState(false);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    const ctl = new AbortController();
    api.get<Config>(endpoint, { signal: ctl.signal }).then(({ data }) => {
      if (!ctl.signal.aborted && data?.policy) { setConfig(data); setPolicy(data.policy); }
    }).catch(() => { if (!ctl.signal.aborted) setError(true); });
    return () => ctl.abort();
  }, [attempt]);

  function change(next: Policy) {
    setPolicy(next);
    setSaved(false);
    setPreview(undefined);
  }

  async function submit(save: boolean) {
    if (!config || !policy || disabled || busy) return;
    setBusy(true);
    setSaved(false);
    setError(false);
    try {
      const body = { policy, revision: config.revision };
      if (save) {
        const result = await api.put<Config>(endpoint, { ...body, preview: preview?.preview });
        setConfig(result.data);
        setPreview(undefined);
        setSaved(true);
        onSave();
      } else {
        setPreview((await api.post<Preview>(endpoint + '/preview', body)).data);
      }
    } catch {
      setPreview(undefined);
      setError(true);
    } finally { setBusy(false); }
  }

  const locked = disabled || busy || error;
  return <details className="border-t border-[var(--cm-border-subtle)] pt-2">
    <summary className="cursor-pointer py-1 font-semibold">{t('异地保留策略', 'Offsite retention')} · {config ?
      (config.policy.automatic ? t('自动清理已开启', 'Automatic expiry on') : t('自动清理已关闭', 'Automatic expiry off'))
      : error ? t('读取失败', 'Unavailable') : t('读取中…', 'Loading…')}</summary>
    {policy && config && <form className="space-y-3 pt-2" onSubmit={e => { e.preventDefault(); void submit(false); }}>
      <div className="flex flex-wrap items-end gap-3">
        <Field label={t('保留最近几份完整定时备份', 'Full scheduled copies to keep')}>
          <Input type="number" min={1} max={365} required disabled={locked} value={String(policy.keep || '')}
            onChange={(_, d) => change({ ...policy, keep: Number(d.value) })} />
        </Field>
        <Field label={t('至少保留天数', 'Minimum age in days')}>
          <Input type="number" min={1} max={3650} required disabled={locked} value={String(policy.days || '')}
            onChange={(_, d) => change({ ...policy, days: Number(d.value) })} />
        </Field>
        <Checkbox disabled={locked || (!config.can_expire && !policy.automatic)} checked={policy.automatic}
          label={t('每小时自动清理', 'Expire hourly')} onChange={(_, d) => change({ ...policy, automatic: !!d.checked })} />
      </div>
      <p>{t('只清理本地归档已删除、超过保留份数和天数的定时副本。每次最多 10 份，删除后无法撤销。',
        'Only scheduled copies beyond both limits with deleted local archives expire. Up to 10 per run. Deletion is permanent.')}</p>
      {!config.can_expire && <p className="text-[var(--cm-muted)]">{t('未配置独立清理账号，可保存保留规则并预览。', 'No dedicated cleanup account. You can save rules and preview expiry.')}</p>}
      {preview && <div role="status" className="break-all">
        <p>{t('本批可清理', 'Eligible this batch')} {preview.ids.length} · {preview.bytes.toLocaleString(locale)} B</p>
        {preview.ids.map(id => <p key={id}>{id}</p>)}
      </div>}
      <div className="flex flex-wrap items-center gap-2">
        <Button type="submit" className={button} disabledFocusable={locked}>{t('预览异地清理', 'Preview expiry')}</Button>
        <Button type="button" className={button} disabledFocusable={locked || (policy.automatic && (!preview || !config.can_expire))}
          onClick={e => { if (e.currentTarget.form?.reportValidity()) void submit(true); }}>
          {policy.automatic ? t('确认并启用自动清理', 'Confirm automatic expiry') : t('保存保留策略', 'Save retention policy')}
        </Button>
        {busy && <span role="status">{t('处理中…', 'Working…')}</span>}
        {saved && <span role="status">{t('策略已保存', 'Policy saved')}</span>}
      </div>
    </form>}
    {error && <p role="alert">{t('策略或副本已变化，或请求失败。请重新读取。', 'Policy or copies changed, or request failed. Reload to check.')}
      <Button type="button" className={button} onClick={() => { setError(false); setConfig(undefined); setPolicy(undefined); setAttempt(x => x + 1); }}>{t('重新读取', 'Reload')}</Button>
    </p>}
  </details>;
}
