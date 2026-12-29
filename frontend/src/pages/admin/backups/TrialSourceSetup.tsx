import { useEffect, useState } from 'react';
import { Badge, Button, Checkbox, Field, Input, MessageBar, MessageBarBody } from '@fluentui/react-components';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';
import { downloadTrialJson } from './trialRestoreHandoff';

type Discovery = { kind: string; database: string; server_uuid: string; migration_catalog_sha256: string; namespace: string };
const dnsName = '[a-z0-9]([a-z0-9.\\-]*[a-z0-9])?';
const button = 'max-md:!min-h-11';

export default function TrialSourceSetup({ checking, error, onCheck }: { checking: boolean; error: boolean; onCheck: () => void }) {
  const { locale } = useI18n();
  const t = (zh: string, en: string) => locale.startsWith('zh') ? zh : en;
  const [info, setInfo] = useState<Discovery>();
  const [failed, setFailed] = useState(false);
  const [target, setTarget] = useState(false);
  const [lite, setLite] = useState(true);
  const [offsite, setOffsite] = useState(false);
  const [downloaded, setDownloaded] = useState(false);
  const [duplicate, setDuplicate] = useState(false);

  useEffect(() => {
    if (checking) return;
    const controller = new AbortController();
    api.get<Discovery>('/admin/system-backup/trial/environment/discovery', { signal: controller.signal })
      .then(({ data }) => {
        if (!controller.signal.aborted) { setInfo(data); setFailed(false); }
      }).catch(() => { if (!controller.signal.aborted) setFailed(true); });
    return () => controller.abort();
  }, [checking]);

  const field = (name: string, label: string, initial = '', pattern = dnsName) =>
    <Field label={label} required className="min-w-0"><Input required name={name} pattern={pattern}
      defaultValue={initial} maxLength={253} autoComplete="off" className="w-full" /></Field>;

  return <section className="app-panel min-w-0 space-y-4 p-4 text-sm" aria-labelledby="source-setup">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex flex-wrap items-center gap-3">
        <h2 className="text-base font-semibold" id="source-setup">{target ? t('首次接入恢复端', 'Set up recovery') : t('首次接入备份', 'Set up backups')}</h2>
        <Badge appearance="outline">{target ? t('使用加密恢复包', 'Encrypted recovery kit') : t('无需恢复端', 'No restore site required')}</Badge>
      </div>
      <Button className={button} disabled={checking} onClick={onCheck}>{failed || error ? t('重试', 'Retry') : t('检查接入状态', 'Check setup status')}</Button>
    </div>
    {(failed || error) && <MessageBar intent="error"><MessageBarBody>{t('无法读取当前环境，请检查 CM 数据库连接和访问权限。', 'Cannot inspect the current site. Check the CM database connection and permissions.')}</MessageBarBody></MessageBar>}
    {!info && !failed && <p role="status">{t('正在检查数据库和部署环境…', 'Checking the database and deployment…')}</p>}
    {info && <div className="flex flex-wrap gap-2">
      {[false, true].map(recovery => <Button key={String(recovery)} type="button" className={button} aria-pressed={target === recovery}
        appearance={target === recovery ? 'primary' : 'secondary'} onClick={() => {
          if (target === recovery) return;
          setTarget(recovery); setOffsite(recovery); setLite(true); setDuplicate(false); setDownloaded(false);
        }}>{recovery ? t('从备份恢复', 'Recover from backup') : t('开通备份', 'Enable backups')}</Button>)}
    </div>}
    {info && <form key={String(target)} className="space-y-4" onChange={() => { setDuplicate(false); setDownloaded(false); }}
      onSubmit={event => {
        event.preventDefault();
        const data = Object.fromEntries(new FormData(event.currentTarget));
        for (const key of Object.keys(data)) if (!data[key]) delete data[key];
        const claims = [data.artifact_claim, data.workspace_claim, data.schedule_workspace_claim, data.skill_hub_claim].filter(Boolean);
        if (new Set(claims).size !== claims.length) { setDuplicate(true); return; }
        if (target) downloadTrialJson('target-setup.json', { ...info, ...data, kind: 'clawmanager.target-setup.v1', target_isolation_confirmed: true });
        else downloadTrialJson('source-setup.json', { ...info, ...data });
        setDownloaded(true);
      }}>
      <div className="flex flex-wrap items-center gap-x-5 gap-y-1 border-b border-[var(--cm-border-subtle)] pb-3">
        <span className="break-all">{t('当前数据库', 'Database')} · {info.database}</span>
        <span className="text-[var(--cm-success)]">{t('已识别数据库和迁移版本', 'Database and migration catalog detected')}</span>
      </div>
      <div className="grid min-w-0 gap-3 md:grid-cols-2 xl:grid-cols-3">
        {field('cluster', target ? t('恢复集群标识', 'Recovery cluster ID') : t('源集群标识', 'Source cluster ID'))}
        {info.namespace ? <Field label={t('当前命名空间', 'Current namespace')}><Input readOnly value={info.namespace} /></Field>
          : field('namespace', t('命名空间', 'Namespace'))}
        {field('artifact_claim', target ? t('空导入卷 PVC', 'Empty import PVC') : t('备份存储卷 PVC', 'Backup storage PVC'))}
        {field('owner_dsn_secret', t('数据库管理凭据 Secret 名称', 'Database owner Secret name'))}
        {field('ca_configmap', t('受信任证书 ConfigMap 名称', 'Trusted CA ConfigMap name'))}
      </div>
      <div className="space-y-3 border-y border-[var(--cm-border-subtle)] py-3">
        {target && <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
          {field('database', t('空业务库名', 'Empty business database'), 'cm_drill_trial_restore', 'cm_drill_trial_[a-z0-9_]+')}
          {field('server_uuid', t('目标 MySQL UUID', 'Target MySQL UUID'), info.server_uuid, '[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}')}
          {field('instance_storage_class', t('实例存储类', 'Instance storage class'))}
          <Field label={t('Skill Hub 空卷 PVC（选填）', 'Empty Skill Hub PVC (optional)')}><Input name="skill_hub_claim" pattern={dnsName} /></Field>
          <Field label={t('团队 Redis Secret（选填）', 'Team Redis Secret (optional)')}><Input name="team_redis_secret" pattern={dnsName} /></Field>
        </div>}
        <Checkbox checked={lite} onChange={(_, v) => setLite(!!v.checked)} label={target ? t('恢复 Lite 工作区', 'Restore Lite workspaces') : t('包含 Lite 工作区，支持定时备份', 'Include Lite workspaces and enable scheduling support')} />
        {lite && <div className="grid gap-3 md:grid-cols-2">
          {field('workspace_claim', target ? t('空工作区 PVC', 'Empty workspace PVC') : t('手动备份快照 PVC', 'Manual snapshot PVC'))}
          {!target && field('schedule_workspace_claim', t('定时备份实时工作区 PVC', 'Live workspace PVC for schedules'))}
        </div>}
        {duplicate && <p role="alert" className="text-[var(--cm-error)]">{target ? t('请使用不同的恢复卷。', 'Use separate recovery volumes.') : t('备份卷、快照卷和实时工作区必须使用不同的 PVC。', 'Use separate claims for backups, snapshots and live workspaces.')}</p>}
        <Checkbox checked={offsite} onChange={(_, v) => setOffsite(!!v.checked)} label={t('接入 S3 或 MinIO 异地存储', 'Connect S3 or MinIO storage')} />
        {offsite && <div className="max-w-xl">{field(target ? 'recovery_endpoint' : 'offsite_endpoint', t('HTTPS 服务地址（主机名，可带端口）', 'HTTPS host and optional port'), '', dnsName + '(:[1-9][0-9]{0,4})?')}</div>}
      </div>
      {target && <Checkbox required label={t('已确认目标命名空间、业务库和恢复卷与原系统隔离，业务库和恢复卷为空。', 'The recovery namespace, business database and volumes are isolated. The database and volumes are empty.')} />}
      <p className="text-[var(--cm-muted)]">{t('接入文件仅包含资源名称和环境标识。由集群管理员完成安装后，在此检查接入状态。', 'The setup file contains only resource references and site identifiers. Check setup status here after the cluster administrator installs it.')}</p>
      <div className="flex flex-wrap items-center gap-3">
        <Button type="submit" appearance="primary" className={button} disabled={checking || failed || error}>{t('下载接入文件', 'Download setup file')}</Button>
        {downloaded && <span role="status">{t('已生成接入文件，等待集群安装。', 'Setup file generated. Awaiting installation.')}</span>}
      </div>
    </form>}
  </section>;
}
