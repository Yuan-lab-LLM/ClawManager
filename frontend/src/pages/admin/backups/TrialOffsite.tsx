import { type ReactNode, useEffect, useRef, useState } from 'react';
import { Badge, Button, Field, Input, MessageBar, MessageBarBody } from '@fluentui/react-components';
import { isAxiosError } from 'axios';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';

import TrialOffsiteRetention from './TrialOffsiteRetention';

type Settings = { managed: boolean; enabled: boolean; endpoint: string; region: string; bucket: string; revision?: string };
const endpoint = '/admin/system-backup/trial/offsite';
const button = 'max-md:!min-h-11';

export default function TrialOffsite({ registered, disabled, onSave, recovery = false, children }: {
  recovery?: boolean; children?: ReactNode;
  registered: boolean; disabled: boolean; onSave: () => void;
}) {
  const { locale } = useI18n();
  const t = (zh: string, en: string) => locale.startsWith('zh') ? zh : en;
  const [settings, setSettings] = useState<Settings>();
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(true);
  const [retry, setRetry] = useState(0);
  const [busy, setBusy] = useState<'test' | 'save'>();
  const [problem, setProblem] = useState('');
  const [success, setSuccess] = useState('');
  const trigger = useRef<HTMLButtonElement>(null);
  const form = useRef<HTMLFormElement>(null);
  const labels: Record<string, string> = {
    https: t('请通过 HTTPS 打开管理页面再提交访问密钥。', 'Use HTTPS to submit access credentials.'),
    configuration: t('无法读取异地存储配置，请检查专用凭据和访问权限。', 'Cannot read storage configuration. Check credentials and permissions.'),
    invalid: t('请检查存储桶、区域和两项访问密钥。', 'Check the bucket, region and both access credentials.'),
    listing: t('无法读取备份列表，请检查存储桶和列出版本的权限。', 'Cannot list backups. Check bucket and version listing permissions.'),
    version_unavailable: t('无法读取备份版本，请检查读取权限。', 'Cannot read the selected version. Check read permissions.'),
    connection: t('无法检查存储桶。请核对地址、证书、凭据和桶权限。', 'Cannot check the bucket. Verify the address, certificate, credentials and bucket permissions.'),
    versioning: t('请先在存储桶开启版本管理。', 'Enable bucket versioning first.'),
    readback: t('测试文件写入或读回失败，请检查写入和按版本读取权限。', 'Test upload or readback failed. Check write and versioned read permissions.'),
    stale: t('保存未确认，请重新读取配置和权限。', 'Save not confirmed. Reload the configuration and check permissions.'),
    unknown: t('请求未完成，请重新检查存储状态。', 'Request incomplete. Check storage status again.'),
  };

  useEffect(() => {
    if (!registered) return;
    const controller = new AbortController();
    api.get<Settings>(endpoint, { signal: controller.signal, timeout: 12000 })
      .then(({ data }) => { if (!controller.signal.aborted) setSettings(data); })
      .catch(() => { if (!controller.signal.aborted) setProblem('configuration'); })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [registered, retry]);

  function close() {
    setOpen(false);
    setProblem('');
    setSuccess('');
    requestAnimationFrame(() => trigger.current?.focus());
  }

  async function submit(save: boolean) {
    if (!settings || busy || disabled || (open && !form.current?.reportValidity())) return;
    if (open && !window.isSecureContext) { setProblem('https'); return; }
    const body = open && form.current ? { ...Object.fromEntries(new FormData(form.current)), revision: settings.revision } : {};
    setBusy(save ? 'save' : 'test');
    setProblem('');
    setSuccess('');
    try {
      if (save) {
        const res = await api.put<Settings>(endpoint, body, { timeout: 30000 });
        setSettings(res.data);
        close();
        onSave();
        setSuccess(recovery ? t('已保存异地存储连接。', 'Storage connection saved.') : t('连接校验通过，新备份将自动复制到异地。', 'Connection verified. New backups will be copied offsite.'));
      } else {
        await api.post(endpoint + '/test', body, { timeout: 30000 });
        setSuccess(recovery ? t('已连接，可查询备份列表。', 'Connected. Backup listing is available.') : t('连接正常，测试文件已按版本读回。', 'Connected. The test object was verified by version.'));
      }
    } catch (e) {
      setProblem(isAxiosError(e) ? e.response?.data?.code || 'unknown' : 'unknown');
    } finally { setBusy(undefined); }
  }

  if (!registered) return <p className="text-sm text-[var(--cm-muted)]">
    {t('仅保存本地备份 · 未登记异地存储', 'Local backups only · Offsite storage not registered')}
  </p>;
  const locked = disabled || !!busy || loading;
  const test = <Button type="button" className={button} disabledFocusable={locked} onClick={() => void submit(false)}>
    {busy === 'test' ? t('正在测试…', 'Testing…') : t('测试连接', 'Test connection')}
  </Button>;
  return <section className="app-panel min-w-0 space-y-3 p-4 text-sm" aria-labelledby="offsite-title">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex min-w-0 flex-wrap items-center gap-3">
        <h2 id="offsite-title" className="text-base font-semibold">{recovery ? t('异地备份', 'Offsite backups') : t('异地存储', 'Offsite storage')}</h2>
        {loading ? <span role="status">{t('正在读取…', 'Loading…')}</span> : settings && <>
          <Badge appearance="outline">{recovery ? (settings.enabled ? t('已配置', 'Configured') : t('未配置', 'Not configured')) : settings.enabled ? t('已启用自动复制', 'Automatic copies enabled') : t('仅本地备份', 'Local only')}</Badge>
          <span className="break-all">{[settings.endpoint, settings.bucket, settings.region].filter(Boolean).join(' · ')}</span>
        </>}
      </div>
      {settings && !loading && <div className="flex flex-wrap gap-2">
        {!open && settings.enabled && test}
        {settings.managed && <Button type="button" ref={trigger} aria-expanded={open} className={button}
          disabledFocusable={!!busy || (disabled && !open)} onClick={() => {
            if (open) close();
            else { setOpen(true); setProblem(''); setSuccess(''); requestAnimationFrame(() => form.current?.querySelector<HTMLInputElement>('input:not([readonly])')?.focus()); }
          }}>{open ? t('取消', 'Cancel') : settings.enabled ? t('更换访问密钥', 'Rotate credentials') : t('配置异地存储', 'Configure storage')}</Button>}
      </div>}
    </div>
    {open && settings && <form ref={form} className="space-y-3 border-t border-[var(--cm-border-subtle)] pt-3" autoComplete="off"
      onSubmit={event => { event.preventDefault(); void submit(true); }} onKeyDown={event => {
        if (event.key === 'Escape' && !busy) { event.preventDefault(); close(); }
      }} onChange={() => { setSuccess(''); setProblem(''); }}>
      <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-4">
        <Field label={t('存储桶', 'Bucket')} required><Input name="bucket" required readOnly={settings.enabled || !!busy} defaultValue={settings.bucket} maxLength={63} /></Field>
        <Field label={t('区域', 'Region')} required><Input name="region" required readOnly={settings.enabled || !!busy} defaultValue={settings.region || 'us-east-1'} maxLength={63} /></Field>
        <Field label={t('访问密钥 ID', 'Access key ID')} required><Input name="access_key" required readOnly={!!busy} autoComplete="off" maxLength={256} /></Field>
        <Field label={t('访问密钥密码', 'Secret access key')} required><Input name="secret_key" type="password" required readOnly={!!busy} autoComplete="new-password" maxLength={2048} /></Field>
      </div>
      <p className="text-[var(--cm-muted)]">{recovery ? t('请使用只读账号。测试和保存仅查询备份列表，有备份时会尝试读取最新版本。', 'Use read-only credentials. Testing and saving list versions and check read access when a backup exists.') : t('测试和保存都会写入一个小型测试文件并按版本读回。保存后仅自动复制新备份。', 'Testing and saving write a small test object and verify its version. Only new backups are copied automatically.')}</p>
      <div className="flex flex-wrap gap-2">{test}<Button type="submit" appearance="primary" className={button} disabledFocusable={locked}>
        {busy === 'save' ? t('正在验证…', 'Verifying…') : settings.enabled ? t('验证并更新密钥', 'Verify and update credentials') : recovery ? t('验证并保存', 'Verify and save') : t('验证并启用', 'Verify and enable')}
      </Button></div>
    </form>}
    {problem && <MessageBar intent="error" layout="multiline"><MessageBarBody>{labels[problem] || labels.unknown}
      {(!settings || problem === 'stale' || problem === 'unknown') && <Button type="button" className={button} onClick={() => {
        setOpen(false); setLoading(true); setSettings(undefined); setProblem(''); setSuccess(''); setRetry(n => n + 1);
      }}>{t('重新读取', 'Reload')}</Button>}
    </MessageBarBody></MessageBar>}
    {success && <p role="status" className="text-[var(--cm-success)]">{success}</p>}
    {settings?.enabled && !open && children}
    {settings?.enabled && settings.managed && !recovery && !open && <TrialOffsiteRetention disabled={locked}
      onSave={() => { setLoading(true); setRetry(n => n + 1); onSave(); }} />}
  </section>;
}
