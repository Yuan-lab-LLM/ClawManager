import { useEffect, useState } from 'react';
import { Badge, Button, MessageBar, MessageBarBody } from '@fluentui/react-components';
import { Open16Regular } from '@fluentui/react-icons';
import { downloadTrialBlob, isTrialBackupID } from './trialRestoreHandoff';
import ConfirmDialog from '../../../components/ConfirmDialog';
import api from '../../../services/api';
import { useI18n } from '../../../contexts/I18nContext';

export type ReprepareStatus = {
  state: 'ready' | 'unregistered' | 'unavailable' | 'busy' | 'running' | 'failed' | 'handoff';
  restore_run_id: string;
  backup_id: string;
  job_uid?: string;
  counts?: { users?: number; instances?: number };
};

type Props = {
  admitted: boolean;
  status: ReprepareStatus;
  checking: boolean;
  error: boolean;
  onCheck: () => void;
  onUpdate: (status: ReprepareStatus) => void;
};

export default function TrialReprepare({ admitted, status, checking, error, onCheck, onUpdate }: Props) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const [confirmation, setConfirmation] = useState<ReprepareStatus>();
  const [submitting, setSubmitting] = useState(false);
  const [uncertain, setUncertain] = useState(false);
  const running = status.state === 'running';
  useEffect(() => {
    if (!running || checking || error) return;
    const timer = window.setTimeout(onCheck, 4000);
    return () => window.clearTimeout(timer);
  }, [running, checking, error, onCheck]);

  const message = {
    ready: zh ? '重新准备会暂停当前业务，归档本轮数据并保留已导入的备份包。' : 'Preparing again pauses the current site, archives its data and keeps imported backups.',
    unregistered: zh ? '当前恢复不受影响。下次导入前，请将登记信息交给平台管理员配置归档任务。'
      : 'Your current restore is unaffected. Before the next import, send the registration details to your platform administrator to set up archiving.',
    busy: zh ? '请先停止所有实例和团队，等待进行中的任务结束。' : 'Stop all instances and teams and wait for pending tasks to finish.',
    unavailable: zh ? '无法确认数据和归档任务是否就绪，已阻止重新准备。' : 'Preparation is blocked because the data or archive job could not be verified.',
    running: zh ? '正在归档并重新准备。切换期间页面会短暂断开，请稍后用原管理账号登录。' : 'Archiving and preparing the target. The site may disconnect briefly. Sign in again with the original management account.',
    failed: zh ? '归档任务失败。请联系平台管理员检查归档和恢复环境。' : 'The archive job failed. Ask the platform administrator to check the archive and restore target.',
    handoff: zh ? '归档任务已结束，请用原管理账号重新登录并检查恢复环境。' : 'The archive job has finished. Sign in with the original management account and check the restore target.',
  };
  const valid = admitted && isTrialBackupID(status.backup_id) && /^[a-f0-9]{64}$/.test(status.restore_run_id);
  const canStart = valid && !error && !checking && !submitting && !uncertain && status.state === 'ready' && !!status.job_uid;
  const failed = !valid || error || uncertain;
  const canRegister = !failed && (status.state === 'unregistered' || status.state === 'failed');
  const { users, instances } = status.counts ?? {};
  function downloadRegistration() {
    if (!canRegister || checking) return;
    const { backup_id, restore_run_id, state } = status;
    const registration = { runtime_admitted: true, reprepare: { backup_id, restore_run_id, state } };
    downloadTrialBlob('readiness.json', new Blob([JSON.stringify(registration, null, 2)], { type: 'application/json' }));
  }
  async function submit() {
    if (!confirmation || !canStart || confirmation.backup_id !== status.backup_id || confirmation.restore_run_id !== status.restore_run_id || confirmation.job_uid !== status.job_uid) return;
    setSubmitting(true);
    try {
      const { data } = await api.post<{ reprepare: ReprepareStatus }>('/admin/system-backup/trial/environment/reprepare', {
        restore_run_id: confirmation.restore_run_id, job_uid: confirmation.job_uid, archive_current: true,
      });
      if (data.reprepare.backup_id !== confirmation.backup_id || data.reprepare.restore_run_id !== confirmation.restore_run_id || !['running', 'handoff'].includes(data.reprepare.state)) {
        setUncertain(true);
      } else {
        onUpdate(data.reprepare);
      }
    } catch {
      // The Job may have started even if CM disconnected. Only re-read its state.
      setUncertain(true);
    } finally {
      setConfirmation(undefined);
      setSubmitting(false);
    }
  }
  return <div className="min-w-0 space-y-4 text-sm">
    {valid && <section aria-labelledby="trial-current" className="app-panel flex min-w-0 flex-wrap items-center justify-between gap-4 p-4">
      <div className="min-w-0 space-y-2">
        <div className="flex flex-wrap items-center gap-3">
          <h2 id="trial-current" className="text-base font-semibold text-[var(--cm-ink)]">{zh ? '本轮恢复' : 'Current restore'}</h2>
          <Badge appearance="outline" color="success">{zh ? '数据已恢复' : 'Data restored'}</Badge>
          {users !== undefined && instances !== undefined && <span className="tabular-nums">
            {zh ? `${users.toLocaleString(locale)} 个用户 · ${instances.toLocaleString(locale)} 个实例`
              : `${users.toLocaleString(locale)} users · ${instances.toLocaleString(locale)} instances`}
          </span>}
        </div>
        <p className="text-[var(--cm-muted)]">{zh ? '备份 ID' : 'Backup ID'} <code className="break-all">{status.backup_id}</code></p>
      </div>
      {!running && status.state !== 'handoff' && !failed && <Button as="a" appearance="primary" className="max-md:!min-h-11"
        href="/restore-results" target="_blank" rel="noopener noreferrer" icon={<Open16Regular />} iconPosition="after"
        aria-label={zh ? '查看恢复结果（新标签页）' : 'View restore results (new tab)'}>
        {zh ? '查看恢复结果' : 'View restore results'}
      </Button>}
    </section>}
    <section aria-labelledby="trial-reprepare" className="app-panel min-w-0 space-y-3 p-4">
      <h2 id="trial-reprepare" className="text-base font-semibold text-[var(--cm-ink)]">{zh ? '准备下一轮恢复' : 'Prepare the next restore'}</h2>
      <MessageBar layout="multiline" intent={failed || status.state === 'failed' ? 'error' : status.state === 'ready' ? 'warning' : 'info'}>
        <MessageBarBody><span role="status">{failed
          ? (zh ? '无法确认任务状态。请重新检查，切换期间可能需要重新登录。' : 'Could not confirm the job status. Check again or sign in after the switch.')
          : message[status.state]}</span></MessageBarBody>
      </MessageBar>
      <div className="flex flex-wrap gap-2">
        {canRegister && <Button className="max-md:!min-h-11" disabled={checking} onClick={downloadRegistration}>
          {zh ? '下载登记信息' : 'Download registration details'}
        </Button>}
        {status.state === 'ready' && !failed && <Button className="max-md:!min-h-11" disabled={!canStart} onClick={() => setConfirmation(status)}>
          {zh ? '归档并重新准备' : 'Archive and prepare again'}
        </Button>}
        {(!running || failed) && <Button className="max-md:!min-h-11" disabled={checking || submitting} onClick={() => { setUncertain(false); onCheck(); }}>
          {zh ? '重新检查' : 'Check again'}
        </Button>}
      </div>
    </section>
    <ConfirmDialog open={!!confirmation} loading={submitting} destructive
      title={zh ? '暂停业务并重新准备恢复环境？' : 'Pause the site and prepare the target again?'}
      message={zh ? '本轮数据库、工作区和技能文件将归档保留。当前会话会断开，完成后请使用原管理账号登录空恢复环境。'
        : 'The current database, workspaces and skill files will be archived. This session will disconnect. Use the original management account to sign in to the empty restore target.'}
      confirmLabel={zh ? '确认归档并重新准备' : 'Confirm archive and preparation'} cancelLabel={zh ? '取消' : 'Cancel'}
      onCancel={() => setConfirmation(undefined)} onConfirm={() => void submit()} />
  </div>;
}
