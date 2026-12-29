import { RestoreChecks, type WorkspaceCapacity } from './TrialRestoreChecks';
import { checkStage, type RestoreCheck } from './trialCheckLabels';
import { PreflightSummary, RestoreIssue, RestoreProgress } from './TrialRestoreDiagnostics';
import TrialArchiveSwitch from './TrialArchiveSwitch';
import type { SwitchTarget } from './archiveStep';
import TrialArchives from './TrialArchives';
import TrialImports from './TrialImports';
import TrialRetention from './TrialRetention';
import TrialBackupSchedule from './TrialBackupSchedule';
import TrialReprepare from './TrialReprepare';
import TrialComparison, { type Comparison } from './TrialComparison';
import { BackupNotifications, RestoreAlert } from './BackupAlerts';
import TrialOverview from './TrialOverview';
import TrialAudit from './TrialAudit';
import OffsiteStatus, { type OffsiteCopy } from './OffsiteStatus';
import TrialSourceSetup from './TrialSourceSetup';
import TrialRecoveryCopies from './TrialRecoveryCopies';
import TrialOffsite from './TrialOffsite';
import TrialHistory, { type Entry, type HistoryHandle } from './TrialHistory';
import { useCallback, useEffect, useRef, useState } from 'react';
import { isAxiosError } from 'axios';
import { Badge, Button, MessageBar, MessageBarBody, MessageBarTitle } from '@fluentui/react-components';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';
import ConfirmDialog from '../../../components/ConfirmDialog';
import TrialEnvironment, { type TrialEnvironmentStatus, type TrialReadiness as Readiness } from './TrialEnvironment';
import TrialBackupDetails from './TrialBackupDetails';
import TrialBackupScope, { type TrialBackupSelection } from './TrialBackupScope';
import TrialRestoreStartChecks, { type RestoreInstanceStart } from './TrialRestoreStartChecks';
import { trialHistoryLabel, type TrialNativeSessionSource } from './trialHistoryRuntime';
import {
  createTrialHandoff, downloadTrialBlob, downloadTrialJson, isTrialBackupID, matchesTrialHandoff, readTrialHandoff, type TrialRestoreHandoff,
} from './trialRestoreHandoff';

const route = '/admin/system-backup/trial';
type RuntimeActivation = { backupID: string; namespace: string; proof: string };
type Task = {
  offsite?: OffsiteCopy;
  restore_checks?: RestoreCheck[];
  archive_deleted?: boolean;
  started_ms?: number;
  finished_ms?: number;
  history_error?: boolean;
  archive_bytes?: number;
  progress?: { total: number; completed: number; entries?: number; bytes?: number; instance_id?: string };
  operation?: 'reset_restore';
  id: string;
  backup_id?: string;
  status: 'running' | 'succeeded' | 'failed';
  stage: string;
  error?: string;
  readback_verified: boolean;
  backup_mode?: 'all' | 'selected' | 'team' | 'lite_site';
  ciphertext_sha256?: string;
  counts?: Record<string, number>;
  hermes_history?: { sessions: number; messages: number; transcript_sha256: string };
  native_history?: { runtime: TrialNativeSessionSource['runtime']; sessions: number; messages: number; transcript_sha256: string };
  workspace_files?: { entries: number; file_bytes: number; archive_sha256: string };
  instance_contents?: InstanceContentReceipt[];
  team_backup?: { team_id: number; entries: number; file_bytes: number };
  team_backups?: { team_id: number; entries: number; file_bytes: number }[];
};
type InstanceContentReceipt = Pick<Task, 'hermes_history' | 'native_history' | 'workspace_files'> & {
  user_id: number;
  instance_id: number;
  runtime: keyof typeof trialHistoryLabel;
  workspace_directory?: { relative_dir: string };
};
type RestorePreflight = Pick<Task, 'readback_verified' | 'ciphertext_sha256' | 'counts' | 'hermes_history' | 'native_history' | 'workspace_files' | 'instance_contents' | 'team_backup' | 'team_backups'> & {
  workspace_capacity?: WorkspaceCapacity;
  comparison?: Comparison;
  workspace_directory?: { user_id: number; instance_id: number; relative_dir: string };
  backup_id: string;
  missing?: string;
  instance_starts?: RestoreInstanceStart[];
};

function TeamBackupSummary({ team, counts, zh }: { team: NonNullable<Task['team_backup']>; counts?: Task['counts']; zh: boolean }) {
  const activity = counts ? (zh
    ? `${counts.team_members ?? 0} 名成员 · ${counts.team_events ?? 0} 条历史事件 · `
    : `${counts.team_members ?? 0} members · ${counts.team_events ?? 0} history events · `) : '';
  return <p>{zh
    ? `团队 #${team.team_id} · ${activity}${team.entries} 项共享工作区内容`
    : `Team #${team.team_id} · ${activity}${team.entries} shared workspace entries`}</p>;
}

function InstanceContentReceipts({ items, zh }: { items?: InstanceContentReceipt[]; zh: boolean }) {
  if (!items?.length) return null;
  return <ul className="space-y-1">
    {items.map((item) => {
      const history = item.hermes_history ?? item.native_history;
      return <li key={item.instance_id} className="break-words">
        <span className="font-medium">{trialHistoryLabel[item.runtime]} · #{item.instance_id}</span>
        {history && (zh ? ` · ${history.sessions} 场会话 · ${history.messages} 条消息`
          : ` · ${history.sessions} sessions · ${history.messages} messages`)}
        {item.workspace_files && (zh ? ` · ${item.workspace_files.entries} 项工作区内容`
          : ` · ${item.workspace_files.entries} workspace entries`)}
      </li>;
    })}
  </ul>;
}

function restoreRequestProblem(error: unknown, starting = false) {
  const response = isAxiosError<{ code?: string; restore_missing?: string[] }>(error) ? error.response : undefined;
  if (response?.status === 403) return 'restore_forbidden';
  const code = response?.data?.code;
  if (code === 'trial_task_running' || code === 'history_unavailable') return code;
  const missing = response?.data?.restore_missing?.[0];
  if (typeof missing === 'string' && missing) return missing;
  return starting ? 'restore_unconfirmed' : 'preflight_unavailable';
}

const mountReadinessCodes = new Set(['source_credential', 'restore_credential', 'restore_read_credential', 'encryption_key']);

function waitingForProjectedMaterials(ready?: Readiness) {
  const environment = ready?.environment;
  if (environment?.state !== 'prepared' || !environment.profile) return false;
  const missing = environment.profile.side === 'source' ? ready?.missing : ready?.restore_missing;
  return missing?.some((item) => mountReadinessCodes.has(item)) ?? false;
}

export default function TrialBackupPanel() {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const [ready, setReady] = useState<Readiness>();
  const [task, setTask] = useState<Task>();
  const [backupID, setBackupID] = useState('');
  const [error, setError] = useState(false);
  const [readinessError, setReadinessError] = useState(false);
  const [taskPollError, setTaskPollError] = useState(false);
  const [busy, setBusy] = useState(false);
  const [restoreError, setRestoreError] = useState<string>();
  const [preflight, setPreflight] = useState<RestorePreflight>();
  const [checkingEnvironment, setCheckingEnvironment] = useState(true);
  const [checkingBackup, setCheckingBackup] = useState(false);
  const [preparing, setPreparing] = useState(false);
  const [revision, setRevision] = useState(0);
  const [checkVersion, setCheckVersion] = useState('');
  const [managingImport, setManagingImport] = useState(false);
  const [importRevision, setImportRevision] = useState(0);
  const [archiveRevision, setArchiveRevision] = useState(0);
  const [handoff, setHandoff] = useState<TrialRestoreHandoff>();
  const [handoffError, setHandoffError] = useState<'invalid' | 'placement'>();
  const [readingHandoff, setReadingHandoff] = useState(false);
  const [transferring, setTransferring] = useState<'download' | 'upload'>();
  const [importState, setImportState] = useState<'received' | 'invalid' | 'conflict' | 'unavailable'>();
  const [scopeOpen, setScopeOpen] = useState(false);
  const [confirmReset, setConfirmReset] = useState(false);
  const [switchTarget, setSwitchTarget] = useState<SwitchTarget>();
  const [activation, setActivation] = useState<RuntimeActivation>();
  const [activationError, setActivationError] = useState<'rejected' | 'unverified' | 'team' | 'workspace' | 'reset' | 'restore_target_migrations' | 'restore_target_migrations_unavailable'>();
  const deliveryInput = useRef<HTMLInputElement>(null);
  const historyRef = useRef<HistoryHandle>(null);
  const focusAfterPreflight = useRef(false);
  const checkButton = useRef<HTMLButtonElement>(null);
  const scopeToggle = useRef<HTMLButtonElement>(null);
  const returnToScopeToggle = useRef(false);
  const activateAfterRestore = useRef<string>(undefined);
  const resetTaskID = useRef<string>(undefined);
  const observedReset = useRef<string>(undefined);
  const profile = ready?.environment?.profile;
  const registeredTeamID = profile?.side === 'source' ? profile.source.team_backup?.team_id : undefined;
  const registeredTeamIDs = profile?.side === 'source' ? profile.source.team_backups?.map(({ team_id }) => team_id) : undefined;
  const mayAutofillBackup = !!ready && profile?.side !== 'target';
  const running = task?.status === 'running';
  const resetting = task?.operation === 'reset_restore' && running;
  const resetSucceeded = task?.operation === 'reset_restore' && task.status === 'succeeded';
  const taskMatchesSelection = profile?.side !== 'target' || running || !backupID ||
    !task?.backup_id || task.backup_id === backupID;
  const preparationRunning = ready?.environment?.state === 'running';
  const materialsPending = waitingForProjectedMaterials(ready);
  const actionPending = !!switchTarget || (profile?.side === 'target' && taskPollError) || managingImport || checkingEnvironment || readinessError || running || busy || checkingBackup ||
    preparing || readingHandoff || !!transferring || !!activation;
  const canStartBackup = !!ready && !ready.missing?.length && !actionPending;
  const handoffPlacementDiffers = !!handoff && !!ready && (profile?.side !== 'target' || !matchesTrialHandoff(handoff, profile));
  const resetPending = !!ready?.reset_pending;
  const canCheck = !!ready && !ready.restore_missing?.length && !actionPending && !resetPending && !handoffPlacementDiffers && isTrialBackupID(backupID);
  const matchingPreflight = preflight?.backup_id === backupID ? preflight : undefined;
  const handoffDigestDiffers = !!handoff && matchingPreflight?.readback_verified === true &&
    matchingPreflight.ciphertext_sha256 !== handoff.ciphertext_sha256;
  const restored = profile?.side === 'target' && task?.status === 'succeeded' && task.readback_verified &&
    task.id !== task.backup_id && isTrialBackupID(task.backup_id ?? '') && !!task.ciphertext_sha256;
  const sameRestoredArtifact = restored && task.backup_id === backupID &&
    (!handoff || handoff.ciphertext_sha256 === task.ciphertext_sha256) &&
    (!matchingPreflight?.ciphertext_sha256 || matchingPreflight.ciphertext_sha256 === task.ciphertext_sha256);
  const validDigest = /^[a-f0-9]{64}$/.test(matchingPreflight?.ciphertext_sha256 ?? '');
  const preflightProblem = handoffDigestDiffers ? 'handoff_mismatch' : matchingPreflight?.missing ||
    (ready?.runtime_admitted ? 'target_runtime_admitted' : resetPending ? 'reset_pending' : ready?.restore_missing?.[0]) ||
    (matchingPreflight?.readback_verified !== true || !validDigest ? 'preflight_incomplete' : undefined);
  const canRestore = canCheck && !!matchingPreflight && !preflightProblem && !sameRestoredArtifact;
  const resetAvailable = !ready?.runtime_admitted && profile?.side === 'target' && !!profile.source.lite_site_snapshot_uid &&
    !!profile.target.runtime_activation && ready?.environment?.state === 'prepared';
  const exportHandoff = !task?.archive_deleted && profile?.side === 'source' && task?.status === 'succeeded' && task.readback_verified && task.id === task.backup_id
    ? createTrialHandoff(profile, task.backup_id, task.ciphertext_sha256) : undefined;
  const canActivate = !!profile?.target.runtime_activation && sameRestoredArtifact && !resetPending && !handoffPlacementDiffers &&
    (!matchingPreflight || !preflightProblem);

  const clearHandoff = useCallback(() => {
    setError(false);
    setRestoreError(undefined);
    setHandoff(undefined);
    setHandoffError(undefined);
    setBackupID('');
    setPreflight(undefined);
    setImportState(undefined);
    setActivationError(undefined);
  }, []);

  useEffect(() => {
    if (scopeOpen || !returnToScopeToggle.current || !scopeToggle.current) return;
    returnToScopeToggle.current = false;
    if (document.activeElement === document.body) scopeToggle.current.focus();
  }, [scopeOpen, profile?.side]);

  useEffect(() => {
    const controller = new AbortController();
    api.get<Readiness>(route + '/readiness', { signal: controller.signal })
      .then(({ data }) => {
        if (controller.signal.aborted) return;
        setReady(data);
        setReadinessError(false);
      })
      .catch(() => { if (!controller.signal.aborted) setReadinessError(true); })
      .finally(() => { if (!controller.signal.aborted) setCheckingEnvironment(false); });
    return () => controller.abort();
  }, [revision]);

  useEffect(() => {
    if (!preparationRunning && !materialsPending) return;
    const controller = new AbortController();
    // A completed Job can precede kubelet's next projected Secret refresh.
    const materialDeadline = materialsPending ? Date.now() + 120_000 : undefined;
    let timer = window.setTimeout(poll, 2500);
    async function poll() {
      try {
        const { data } = await api.get<Readiness>(route + '/readiness', { signal: controller.signal });
        if (controller.signal.aborted) return;
        setReady(data);
        setReadinessError(false);
        if (data.environment?.state !== 'running' && !waitingForProjectedMaterials(data)) return;
      } catch {
        if (controller.signal.aborted) return;
      }
      if (!materialDeadline || Date.now() < materialDeadline) timer = window.setTimeout(poll, 2500);
    }
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [preparationRunning, materialsPending]);

  useEffect(() => {
    if (!ready || ready.setup_available || ready.reprepare || activation || switchTarget || busy) return;
    const controller = new AbortController();
    let timer: number | undefined;
    async function poll() {
      try {
        const { data } = await api.get<{ task: Task | null }>(route + '/task', { signal: controller.signal });
        if (controller.signal.aborted) return;
        setTask(data.task ?? undefined);
        setTaskPollError(false);
        if (data.task?.operation === 'reset_restore' && data.task.status !== 'running' && observedReset.current !== data.task.id) {
          observedReset.current = data.task.id;
          setRevision((value) => value + 1);
        }
        if (data.task && data.task.id === resetTaskID.current && data.task.status !== 'running') {
          resetTaskID.current = undefined;
          if (data.task.status === 'succeeded') {
            activateAfterRestore.current = undefined;
            clearHandoff();
          }
        }
        const completed = data.task?.status === 'succeeded' ? data.task.backup_id : undefined;
        if (completed && mayAutofillBackup) setBackupID((current) => current || completed);
      } catch {
        if (!controller.signal.aborted) setTaskPollError(true);
      }
      if (!controller.signal.aborted) timer = window.setTimeout(poll, 2000);
    }
    void poll();
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [revision, ready, mayAutofillBackup, activation, switchTarget, busy, clearHandoff]);

  useEffect(() => {
    if (!activation) return;
    const controller = new AbortController();
    const deadline = Date.now() + 180_000;
    const { backupID, namespace, proof } = activation;
    let timer: number | undefined;
    async function pollRuntime() {
      try {
        const response = await fetch('/api/v1/trial-runtime/activation', {
          headers: { 'X-Trial-Activation-Proof': proof },
          signal: AbortSignal.any([controller.signal, AbortSignal.timeout(5000)]),
          cache: 'no-store',
          redirect: 'error',
        });
        if (response.ok) {
          const identity = await response.json() as { backup_id?: string; namespace?: string };
          if (!controller.signal.aborted && identity.backup_id === backupID && identity.namespace === namespace) {
            localStorage.removeItem('access_token');
            localStorage.removeItem('refresh_token');
            window.location.replace('/login?restored=1');
            return;
          }
        }
      } catch {
        // The old pod exits before the new process serves the admission proof.
      }
      if (controller.signal.aborted) return;
      if (Date.now() >= deadline) {
        setActivationError('unverified');
        setActivation(undefined);
        return;
      }
      timer = window.setTimeout(pollRuntime, 2000);
    }
    void pollRuntime();
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [activation]);

  const activateRuntime = useCallback(async () => {
    if (actionPending || !canActivate || !task?.backup_id || !profile) return;
    const proof = Array.from(crypto.getRandomValues(new Uint8Array(32)), (value) => value.toString(16).padStart(2, '0')).join('');
    setActivationError(undefined);
    setActivation({ backupID: task.backup_id, namespace: profile.target.namespace, proof });
    try {
      await api.post(`${route}/backups/${task.backup_id}/activate-runtime`, { proof, ciphertext_sha256: task.ciphertext_sha256 }, { timeout: 30_000 });
    } catch (failure) {
      // A rollout can close the connection before the old pod returns 202.
      const code = isAxiosError<{ code?: string }>(failure) ? failure.response?.data?.code : undefined;
      const status = isAxiosError(failure) ? failure.response?.status : undefined;
      if (code || (status !== undefined && status < 500)) {
        const reason = code === 'restore_target_migrations' || code === 'restore_target_migrations_unavailable' ? code
          : code === 'trial_activation_workspace_unavailable' ? 'workspace'
          : code === 'reset_pending' ? 'reset'
          : code === 'trial_team_runtime_not_ready' ? 'team' : 'rejected';
        setActivationError(reason);
        setActivation(undefined);
      }
    }
  }, [actionPending, canActivate, profile, task]);

  useEffect(() => {
    if (!task || activateAfterRestore.current !== task.id || !canActivate || actionPending) return;
    activateAfterRestore.current = undefined;
    void activateRuntime();
  }, [actionPending, activateRuntime, canActivate, task]);

  const refreshReadiness = useCallback(() => {
    setCheckingEnvironment(true);
    setReadinessError(false);
    setPreflight(undefined);
    setRestoreError(undefined);
    setRevision((value) => value + 1);
  }, []);

  async function prepareEnvironment() {
    setPreparing(true);
    setError(false);
    try {
      const { data } = await api.post<TrialEnvironmentStatus>(route + '/environment/prepare');
      if (data.state === 'prepared') {
        refreshReadiness();
      } else {
        setReady((current) => current && { ...current, environment: data });
      }
    } catch {
      setError(true);
    } finally {
      setPreparing(false);
    }
  }

  useEffect(() => {
    if (!focusAfterPreflight.current || checkingBackup) return;
    focusAfterPreflight.current = false;
    checkButton.current?.focus();
  }, [checkingBackup, handoff]);

  async function retryRestore(entry: Pick<Entry, 'backup_id' | 'ciphertext_sha256'>) {
    if (!profile || profile.side !== 'target' || !entry.backup_id || !entry.ciphertext_sha256 || resetPending) throw Error();
    const pinned = createTrialHandoff(profile, entry.backup_id, entry.ciphertext_sha256);
    if (!pinned) throw Error();
    clearHandoff();
    setBackupID(entry.backup_id);
    setHandoff(pinned);
    focusAfterPreflight.current = true;
    await checkBackup(entry.backup_id);
  }

  async function checkBackup(id: string) {
    setRestoreError(undefined);
    setCheckingBackup(true);
    setError(false);
    setPreflight(undefined);
    setImportState(undefined);
    setActivationError(undefined);
    try {
      const { data } = await api.post<RestorePreflight>(route + '/backups/' + id + '/preflight', undefined, { timeout: 60_000 });
      if (data?.backup_id !== id) setRestoreError('preflight_mismatch');
      else setPreflight(data);
    } catch (failure) {
      setRestoreError(restoreRequestProblem(failure));
    } finally {
      setCheckingBackup(false);
    }
  }

  function closeBackupScope() {
    setError(false);
    returnToScopeToggle.current = true;
    setScopeOpen(false);
  }

  async function start(restore: boolean, selection?: TrialBackupSelection) {
    if (restore ? !canRestore : !canStartBackup) return;
    setBusy(true);
    setError(false);
    try {
      const suffix = restore ? '/backups/' + backupID + '/restore' : '/backups';
      let digest: string | undefined;
      if (restore) {
        setImportState(undefined);
        setActivationError(undefined);
        const inspection = matchingPreflight;
        if (!inspection || inspection.backup_id !== backupID || !inspection.readback_verified || inspection.missing || !inspection.ciphertext_sha256 ||
            (handoff && inspection.ciphertext_sha256 !== handoff.ciphertext_sha256)) return;
        digest = inspection.ciphertext_sha256;
      }
      const { data } = await api.post<Task>(route + suffix, selection,
        digest ? { params: { expected_ciphertext_sha256: digest } } : undefined);
      if (restore && profile?.target.runtime_activation) activateAfterRestore.current = data.id;
      setTask(data);
      if (!restore) setBackupID('');
      if (selection) {
        closeBackupScope();
      }
      refreshReadiness();
    } catch (failure) {
      if (restore) {
        setPreflight(undefined);
        setRestoreError(restoreRequestProblem(failure, true));
      } else setError(true);
    } finally {
      setBusy(false);
    }
  }

  async function resetRestore() {
    if (!resetAvailable || !profile || actionPending) return;
    setConfirmReset(false);
    setBusy(true);
    setError(false);
    try {
      const { data } = await api.post<Task>(route + '/environment/reset-restore', { revision: profile.revision });
      resetTaskID.current = data.id;
      setTask(data);
    } catch {
      setError(true);
    } finally {
      setBusy(false);
    }
  }

  async function importHandoff(file: File) {
    clearHandoff();
    setReadingHandoff(true);
    try {
      const selection = await readTrialHandoff(file);
      if (profile?.side !== 'target' || !matchesTrialHandoff(selection, profile)) {
        setHandoffError('placement');
        return;
      }
      setBackupID(selection.backup_id);
      setHandoff(selection);
    } catch {
      setHandoffError('invalid');
    } finally {
      setReadingHandoff(false);
    }
  }

  async function downloadDelivery(previous?: Entry) {
    const delivery = previous && profile?.side === 'source' && previous.backup_id
      ? createTrialHandoff(profile, previous.backup_id, previous.ciphertext_sha256) : exportHandoff;
    if (!delivery || actionPending) return;
    setTransferring('download');
    setError(false);
    try {
      if ((previous ?? task)?.backup_mode === 'lite_site') {
        const endpoint = `${route}/backups/${delivery.backup_id}`;
        await api.post(endpoint + '/transfer-ticket', { ciphertext_sha256: delivery.ciphertext_sha256 });
        const link = document.createElement('a');
        link.href = api.getUri({ url: endpoint + '/delivery' });
        link.download = `backup-trial-${delivery.backup_id}.tar`;
        document.body.appendChild(link);
        link.click();
        link.remove();
        return;
      }
      const { data } = await api.get<Blob>(`${route}/backups/${delivery.backup_id}/transfer`, {
        responseType: 'blob',
        params: { expected_ciphertext_sha256: delivery.ciphertext_sha256 },
        timeout: 240_000,
      });
      downloadTrialBlob(`backup-trial-${delivery.backup_id}.tar`, data);
    } catch {
      setError(true);
    } finally {
      setTransferring(undefined);
    }
  }

  async function uploadDelivery(file: File) {
    if (!ready?.import_available || profile?.side !== 'target' || actionPending) return;
    clearHandoff();
    setTransferring('upload');
    setError(false);
    try {
      const { data } = await api.post<TrialRestoreHandoff>(route + '/artifacts/import', file, {
        headers: { 'Content-Type': 'application/x-tar' },
        timeout: profile.source.lite_site_snapshot_uid ? 0 : 240_000,
      });
      const verified = createTrialHandoff(profile, data.backup_id, data.ciphertext_sha256);
      if (!verified || !matchesTrialHandoff(data, profile)) {
        setImportState('invalid');
        return;
      }
      setHandoff(verified);
      setBackupID(verified.backup_id);
      setImportState('received');
      setImportRevision(n => n + 1);
    } catch (err) {
      const code = isAxiosError<{ code?: string }>(err) ? err.response?.data?.code : undefined;
      setImportState(code === 'invalid_trial_artifact_package' ? 'invalid'
        : code === 'trial_artifact_import_conflict' ? 'conflict' : 'unavailable');
    } finally {
      setTransferring(undefined);
    }
  }

  const labels: Record<string, string> = zh ? {
    prepare: '准备', capture: '采集', encrypt: '加密写入', readback: '独立读回',
    restore: '写入隔离库', verify: '恢复对账', done: '已完成',
    reset_restore: '清空隔离恢复数据',
    reset_pending: '上一次清空未完成。请继续清空，再恢复备份或启用入口。',
    target_runtime_admitted: '目标已有启用过的业务数据，已禁止覆盖。仍可导入和检查备份。',
    reset_runtime_active: '隔离运行已启用或实例仍在运行。请联系管理员将目标切回恢复管理状态。',
    target_not_empty: '隔离库中已有恢复数据。恢复另一份备份前，请先清空隔离恢复数据。',
    restore_target_conflict: '备份内容与隔离库中已有的恢复数据不一致。恢复此备份前，请先清空隔离恢复数据。',
    data: '恢复数据校验失败，请联系管理员检查任务。',
    restore_hermes_history: '恢复 Hermes 对话', hermes_history: 'Hermes 对话无法校验或恢复',
    restore_native_history: '恢复实例对话', native_history: '实例对话无法校验或恢复',
    restore_workspace_files: '恢复工作区文件', workspace_files: '工作区文件无法校验或恢复',
    restore_instance_contents: '恢复各实例的会话和工作区',
    lite_site_not_stopped: '请完成 Lite 实例的停止并等待写入结束后重试。',
    lite_site_team_members: '请把成员实例所属团队一并选入备份。',
    restore_workspace_instance: '目标工作区缺少实例根目录，请联系平台准备',
    backup_scope_changed: '选定范围或准备内容已变化，请重新读取后选择。',
    history_unavailable: '任务记录写入失败', running: '运行中', succeeded: '成功', failed: '失败',
    schedule_workspace_unavailable: '无法读取实时工作区，请检查来源和只读挂载。未使用旧快照。',
    schedule_workspace_changed: '采集期间工作区或源数据发生变化，或文件未通过复核。请确认实例和团队已停止后重试。',
    schedule_not_ready: '定时备份执行时源端未就绪，请检查环境。',
    source_credential: '源库凭据', source_isolation: '源库身份或只读授权',
    source_schema: '源库表结构', encryption_key: '备份加密密钥', storage_mounts: '专用存储挂载',
    storage_write_readback: '存储写入或独立读回', restore_isolation: '目标隔离与 MySQL 身份',
    restore_credential: '目标写入凭据', restore_read_credential: '目标只读凭据',
    restore_placement: '隔离目标的存储与命名空间', restore_database_name: '隔离库名称',
    restore_artifact_mount: '备份产物只读挂载',
    restore_artifact_configuration: '请检查导入目录和备份加密密钥',
    restore_artifact_missing: '找不到这份备份的密文或回执',
    restore_artifact_readback: '这份备份的完整性或解密校验失败',
    restore_artifact_changed: '导入密文已变化，请核对交接单后重新预检',
    restore_artifact_writable: '导入卷可写，请重新以只读方式挂载',
    trial_environment_source: '请在已登记的源环境创建备份',
    trial_environment_target: '请在已登记的隔离目标恢复',
    trial_environment_preparation: '环境准备尚未通过',
    restore_target_schema: '目标库缺少用户、配额或实例所需的表结构，请检查迁移',
    restore_target_database: '无法检查目标库的表结构',
    restore_target_migrations: '恢复库缺少当前版本所需的迁移。请平台管理员补齐迁移后重新检查。',
    restore_target_migrations_unavailable: '无法核对恢复库的迁移记录。请检查数据库连接和读取权限。',
    restore_database_mismatch: '写入和只读凭据指向不同的库', restore_accounts_shared: '写入和只读必须使用独立账号',
    restore_writer_database: '无法使用写入凭据连接目标库', restore_writer_isolation: '写入连接的目标库身份不匹配',
    restore_reader_database: '无法使用只读凭据连接或检查目标库', restore_reader_isolation: '只读连接身份或 SELECT 授权不符合要求',
    database_system_trust: '使用系统 CA 信任库', database_ca_invalid: '数据库 CA 文件无法读取或解析',
    restore_writer_grants: '账号需要目标库专属的 SELECT、INSERT、UPDATE、DELETE 权限',
    trial_artifact_import_unavailable: '接收器无法在导入卷写入并读回',
  } : {
    reset_restore: 'Clear isolated restore data', done: 'Completed',
    schedule_workspace_unavailable: 'Check the live workspace and its read-only mount. No previous snapshot was used.',
    schedule_workspace_changed: 'Source data changed or workspace verification failed. Stop instances and teams before retrying.',
    schedule_not_ready: 'The source was not ready at the scheduled time. Check the environment.',
    running: 'Running', succeeded: 'Succeeded', failed: 'Failed',
    reset_pending: 'The previous reset is incomplete. Finish clearing the data before restoring a backup or enabling the entry point.',
    target_runtime_admitted: 'A previously activated site is protected against overwrite. Import and inspection are still available.',
    reset_runtime_active: 'Isolated runtime is enabled or instances are still running. Ask an administrator to return the target to restore mode.',
    target_not_empty: 'The target already contains restored data. Clear isolated restore data before restoring another backup.',
    restore_target_conflict: 'This backup differs from the data already restored on the target. Clear isolated restore data before restoring it.',
    data: 'Restore data validation failed. Ask an administrator to check the task.',
    hermes_history: 'The target Hermes workspace failed its check',
    restore_native_history: 'Restore instance history', native_history: 'Instance history could not be checked or restored',
    workspace_files: 'The target workspace files failed their check',
    restore_instance_contents: 'Restore instance sessions and workspaces',
    lite_site_not_stopped: 'Stop all Lite instances and wait for writes to finish before retrying.',
    lite_site_team_members: 'Include the team that owns the selected member instances.',
    restore_workspace_instance: 'Prepare the instance root directory on the target workspace',
    backup_scope_changed: 'The selection or prepared content changed. Reload the options and select again.',
    restore_artifact_configuration: 'Check the import directory and backup encryption key',
    restore_artifact_missing: 'The backup ciphertext or receipt is missing',
    restore_artifact_readback: 'The backup integrity or decryption check failed',
    restore_artifact_changed: 'The imported ciphertext changed. Check the handoff and run preflight again.',
    restore_artifact_writable: 'Mount the backup import volume as read-only',
    trial_environment_source: 'Create backups in the registered source environment',
    trial_environment_target: 'Restore only in the registered target environment',
    trial_environment_preparation: 'Environment preparation is pending',
    restore_target_schema: 'The target lacks the required user, quota, or instance schema. Check its migrations.',
    restore_target_database: 'Cannot inspect the target database schema',
    restore_target_migrations: 'The restore database is missing required migrations. Ask an administrator to apply them and check again.',
    restore_target_migrations_unavailable: 'Could not verify restore database migrations. Check connectivity and read access.',
    restore_database_mismatch: 'Writer and reader credentials must point to the same target database',
    restore_accounts_shared: 'Writer and reader must use separate accounts',
    restore_writer_database: 'Cannot connect to the target database with the writer credentials',
    restore_writer_isolation: 'The writer connection returned a different target identity',
    restore_reader_database: 'Cannot connect to or inspect the target database with the reader credentials',
    restore_reader_isolation: 'The reader identity or SELECT grants failed validation',
    database_system_trust: 'Uses the system CA trust store', database_ca_invalid: 'Cannot read or parse the database CA file',
    restore_writer_grants: 'The writer needs SELECT, INSERT, UPDATE, and DELETE on the target database',
    trial_artifact_import_unavailable: 'The importer could not write and verify the import volume',
  };
  Object.assign(labels, zh ? { verify_workspace_files: '复核工作区文件' } : {
    prepare: 'Prepare', readback: 'Read and check backup', restore: 'Write target database', verify: 'Verify restored data',
    restore_hermes_history: 'Restore Hermes conversations', restore_workspace_files: 'Restore workspace files',
    verify_workspace_files: 'Verify workspace files', restore_isolation: 'Check target isolation and database identity',
    restore_credential: 'Check target write credentials', restore_read_credential: 'Check target read credentials',
    restore_placement: 'Check target storage and namespace', restore_database_name: 'Check the target database name',
    restore_artifact_mount: 'Check the read-only import mount', encryption_key: 'Check the backup encryption key',
  });
  const label = (code: string) => labels[code] ?? checkStage(code, zh) ?? code.replaceAll('_', ' ');
  Object.assign(labels, zh ? {
    team_not_stopped: '团队未完成整队停止，或仍有任务和写入。',
    team_scope: '团队、账号、成员或工作区与登记范围不符。',
    unregistered_team: '备份范围内有未登记的团队。请先完成团队的备份登记。',
    team_history_archive: '此团队有外部历史归档，当前备份范围无法恢复这些记录。',
    team_configuration: '请核对 团队备份登记及目标存储。',
    skill_hub_packages: '无法核对源端 Skill Hub 安装包，请检查对象存储。',
    skill_hub_target: '请检查目标 Skill Hub 的专用持久卷和挂载权限。',
    team_redis: '目标专用 Redis 不可用或已有数据。',
    team_resources: '无法准备或核对团队成员工作区与目标凭据。',
  } : {
    team_not_stopped: 'The team has not completed a full stop or still has active work or writes.',
    team_scope: 'The team, account, members, or workspace differ from the registration.',
    unregistered_team: 'Some teams in this backup scope are unregistered. Register them before creating the backup.',
    team_history_archive: 'This team has externally archived records outside the current backup scope.',
    team_configuration: 'Check the team backup registration and target storage.',
    skill_hub_packages: 'Could not verify the source Skill Hub packages. Check the object store.',
    skill_hub_target: 'Check the dedicated Skill Hub volume and its mount permissions on the target.',
    team_redis: 'The dedicated target Redis is unavailable or already contains data.',
    team_resources: 'Could not prepare or verify the member workspaces and target credentials.',
  });
  const importStatus = zh ? {
    received: '原件已到目标导入卷，请检查此备份。',
    invalid: '交付包无效，或与当前已登记的源和目标不匹配。',
    conflict: '目标已有同一备份 ID 的不同原件，请核对目标导入卷。',
    unavailable: '导入服务暂不可用，请检查环境后重试。',
  } : {
    received: 'The original files are on the target import volume. Run the backup check.',
    invalid: 'The package is invalid or belongs to a different registered source and target.',
    conflict: 'The target already has different files for this backup ID. Check the import volume.',
    unavailable: 'The import service is unavailable. Check environment readiness and retry.',
  };
  const button = 'app-button-secondary max-md:min-h-11';
  const disclosure = 'w-fit cursor-pointer rounded-sm py-1 font-medium text-[var(--cm-muted)] hover:text-[var(--cm-ink)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--cm-focus)] max-md:py-3';
  const importDeliveryLabel = zh ? '导入备份交付包' : 'Import backup delivery package';
  if (ready?.setup_available && !profile) return <TrialSourceSetup checking={checkingEnvironment} error={readinessError} onCheck={refreshReadiness} />;
  if (switchTarget) return <TrialArchiveSwitch target={switchTarget} onReturn={() => { setSwitchTarget(undefined); refreshReadiness(); }} />;
  if (ready?.reprepare) return <TrialReprepare admitted={ready.runtime_admitted === true} key={ready.reprepare.restore_run_id} status={ready.reprepare}
    checking={checkingEnvironment} error={readinessError} onCheck={refreshReadiness}
    onUpdate={reprepare => setReady({ ...ready, reprepare })} />;

  return <section className="min-w-0 space-y-4" aria-label={zh ? '备份与恢复' : 'Backup and restore'}>
    {profile?.side === 'source' && !scopeOpen &&
      <TrialOverview key={profile.revision} revision={[task?.id, task?.status, revision, archiveRevision, checkVersion].join('/')}
        showRecords={filter => historyRef.current?.show(filter)} />}
    {profile?.side === 'target' && !ready?.runtime_admitted && <RestoreAlert
      revision={[profile.revision, task?.id, task?.status, revision].join('/')}
      onShow={outcome => historyRef.current?.showRestore('', outcome)} />}
    <TrialEnvironment environment={ready?.environment} readiness={ready} checking={checkingEnvironment}
      disabled={running || busy || checkingBackup || readingHandoff || !!transferring} checkDisabled={checkingBackup || preparing || readingHandoff || !!transferring}
      preparing={preparing} label={label} onCheck={() => { setError(false); refreshReadiness(); }}
      onPrepare={() => void prepareEnvironment()} />
    {profile?.side === 'source' && !scopeOpen && <BackupNotifications revision={profile.revision} />}
    {profile?.side === 'source' && !scopeOpen && <TrialOffsite key={'offsite/' + profile.revision} registered={!!profile.source.offsite_secret}
      disabled={actionPending} onSave={() => setRevision(value => value + 1)} />}
    {ready && profile?.side !== 'target' && !scopeOpen && <div className="flex flex-wrap items-start gap-3">
      <Button type="button" appearance="primary" className="max-md:!min-h-11" ref={scopeToggle}
        disabledFocusable={!canStartBackup} aria-expanded={profile?.side === 'source' ? false : undefined}
        onClick={() => profile?.side === 'source' ? setScopeOpen(true) : void start(false)}>
        {zh ? '创建备份' : 'Create backup'}
      </Button>
      {profile?.side === 'source' && profile.source.lite_site_snapshot_uid &&
        <TrialBackupSchedule ready={!ready.missing?.length && !readinessError && !checkingEnvironment} />}
    </div>}
    {scopeOpen && <TrialBackupScope reason={label} key={profile?.source.lite_site_snapshot_uid ?? 'standard'} disabled={!canStartBackup}
      teamID={registeredTeamID} teamIDs={registeredTeamIDs} liteSiteRegistered={!!profile?.source.lite_site_snapshot_uid}
      gatewayRegistered={profile?.side === 'source' && profile.source.ai_gateway_backup === true}
      skillHubRegistered={profile?.side === 'source' && profile.source.skill_hub_backup === true}
      resourcesRegistered={profile?.side === 'source' && profile.source.resources_backup === true}
      onCancel={closeBackupScope} onCreate={(selection) => void start(false, selection)} />}
    {taskPollError && profile?.side === 'target' && <p role="alert" className="text-sm text-[var(--cm-warning)]">
      {zh ? '暂时无法更新恢复任务，正在自动重试。当前显示的是上次获取的状态。' : 'Restore status is unavailable. Retrying automatically. Showing the last known status.'}
    </p>}
    {(error || readinessError || (taskPollError && profile?.side !== 'target')) && <p role="alert" className="text-sm text-[var(--cm-error)]">{zh ? '请求失败，请检查就绪状态后重试。' : 'Request failed. Check readiness and try again.'}</p>}
    {ready?.recovery_store && profile?.side === 'target' && <TrialOffsite key={'recovery/' + profile.revision}
      registered recovery disabled={actionPending} onSave={() => setRevision(value => value + 1)}>
      <TrialRecoveryCopies disabled={actionPending} available={!!ready.import_available && !resetPending && !ready.restore_missing?.length}
        onBusy={setManagingImport} onImport={async pick => {
          const { data } = await api.post<TrialRestoreHandoff>(route + '/offsite/import', pick, {
            timeout: profile.source.lite_site_snapshot_uid ? 0 : 240_000,
          });
          if (data?.backup_id !== pick.backup_id || !matchesTrialHandoff(data, profile)) throw Error();
          setImportRevision(n => n + 1);
          await retryRestore(data);
        }} />
    </TrialOffsite>}
    {ready && profile?.side !== 'source' && <section aria-labelledby="restore-backup-title" className="app-panel min-w-0 space-y-3 p-4 text-sm">
      <h2 id="restore-backup-title" className="text-base font-semibold text-[var(--cm-ink)]">{zh ? '恢复备份' : 'Restore backup'}</h2>
      <p className="text-[var(--cm-muted)]">{zh ? '恢复后的实例默认为停止状态。' : 'Instances are stopped after restore.'}</p>
      {profile?.side === 'target' && <div className="space-y-2">
        <div className="flex flex-wrap items-start gap-x-3 gap-y-1">
          {ready?.import_available && <>
            <button type="button" className={button} disabled={actionPending}
              onClick={() => deliveryInput.current?.click()}>
              {transferring === 'upload' ? (zh ? '正在导入交付包…' : 'Importing the delivery package…') : importDeliveryLabel}
            </button>
            <input ref={deliveryInput} type="file" accept=".tar,application/x-tar" aria-label={importDeliveryLabel} hidden
              disabled={actionPending} onChange={(event) => {
                const file = event.currentTarget.files?.[0];
                event.currentTarget.value = '';
                if (file) void uploadDelivery(file);
              }} />
          </>}
          <details open={!ready?.import_available || undefined} className="min-w-0">
            <summary className={disclosure}>{zh ? '已有备份原件' : 'Use backup files already on the import volume'}</summary>
            <div className="space-y-2 py-1">
              <p className="break-words">{zh ? '先将 .trial 密文和 .receipt 回执放入目标导入卷 ' : 'Place the .trial ciphertext and .receipt on the target import volume '}
                <code>{profile.target.artifact_claim}</code>{zh ? '，再选择交接单。' : ', then select the handoff.'}
              </p>
              <label className="flex min-w-0 flex-wrap items-center gap-2">
                {zh ? '选择恢复交接单' : 'Select a restore handoff'}
                <input type="file" accept=".json,application/json" disabled={actionPending}
                  className="max-w-full text-xs file:mr-2 file:rounded-md file:border-0 file:bg-[var(--cm-subtle)] file:px-2 file:py-1"
                  onChange={(event) => {
                    const file = event.currentTarget.files?.[0];
                    event.currentTarget.value = '';
                    if (file) void importHandoff(file);
                  }} />
              </label>
            </div>
          </details>
        </div>
        {importState && <p role={importState === 'received' ? 'status' : 'alert'} className={importState === 'received' ? 'text-[var(--cm-success)]' : 'text-[var(--cm-error)]'}>
          {importStatus[importState]}
        </p>}
      </div>}
      {(handoffError || handoffPlacementDiffers) && <p role="alert" className="text-sm text-[var(--cm-error)]">
        {handoffError === 'invalid'
          ? (zh ? '无法读取交接单，请选择从源端下载的 JSON 文件。' : 'Cannot read the handoff. Select the JSON file downloaded from the source.')
          : (zh ? '交接单与当前登记的源或目标不匹配。' : 'The handoff does not match the registered source or target.')}
      </p>}
      <div className="flex flex-wrap items-end gap-2">
        <label className="flex min-w-0 flex-col gap-1 text-sm text-[var(--cm-text)]">
          {zh ? '备份 ID' : 'Backup ID'}
          <input value={backupID} maxLength={32} readOnly={!!handoff}
            disabled={actionPending} onChange={(event) => {
            clearHandoff();
            setBackupID(event.target.value.trim());
          }}
            className="app-input w-72 max-w-full font-mono max-md:min-h-11" />
        </label>
        <button ref={checkButton} id="trial-check-backup" type="button" className={button} disabled={!canCheck} onClick={() => canCheck && void checkBackup(backupID)}>
          {checkingBackup ? (zh ? '正在检查备份…' : 'Checking backup…') : (zh ? '检查此备份' : 'Check this backup')}
        </button>
        {!sameRestoredArtifact && <button type="button" className="app-button-primary max-md:min-h-11" disabled={!canRestore}
          onClick={() => void start(true)}>{profile?.target.runtime_activation
            ? (zh ? '恢复并启用隔离运行' : 'Restore and enable isolated runtime')
            : (zh ? '恢复到隔离环境' : 'Restore to isolated target')}</button>}
        {resetAvailable ? <Button appearance="secondary" className="max-md:!min-h-11" disabledFocusable={actionPending}
          onClick={() => { if (!actionPending) setConfirmReset(true); }}>
          {resetting
            ? (zh ? '正在清空恢复数据…' : 'Clearing restored data…')
            : resetPending ? (zh ? '继续清空恢复数据' : 'Resume clearing restored data') : label('reset_restore')}
        </Button> : handoff && <button type="button" className={button} disabled={actionPending} onClick={clearHandoff}>
          {zh ? '清除备份选择' : 'Clear backup selection'}
        </button>}
      </div>
      {restoreError && <MessageBar intent="error" layout="multiline" role="alert"><MessageBarBody>
        <RestoreIssue code={restoreError} zh={zh} label={label} />
      </MessageBarBody></MessageBar>}
      {ready.runtime_admitted && !matchingPreflight &&
        <MessageBar intent="warning"><MessageBarBody>{label('target_runtime_admitted')}</MessageBarBody></MessageBar>}
      {resetPending && !resetting && <MessageBar intent="warning"><MessageBarBody>{label('reset_pending')}</MessageBarBody></MessageBar>}
    </section>}
    <ConfirmDialog open={confirmReset} destructive title={label('reset_restore')}
      message={zh
        ? '这将永久删除目标隔离库中已恢复的账号、实例、团队和专项数据，以及相应工作区。源端和已导入的备份包会保留。'
        : 'This permanently removes restored accounts, instances, teams, catalog data, and their workspaces from the isolated target. The source and imported backup packages are kept.'}
      cancelLabel={zh ? '取消' : 'Cancel'} confirmLabel={zh ? '清空恢复数据' : 'Clear restored data'}
      onCancel={() => setConfirmReset(false)} onConfirm={() => void resetRestore()} />
    {resetSucceeded && !backupID && <p role="status" className="text-sm text-[var(--cm-success)]">
      {zh ? '隔离恢复数据已清空，可以选择备份重新恢复。' : 'Isolated restore data cleared. Select a backup to restore.'}
    </p>}
    {matchingPreflight && <div aria-live="polite" className="app-panel min-w-0 space-y-2 p-4 text-sm text-[var(--cm-text)]">
      <PreflightSummary capacity={matchingPreflight.workspace_capacity} problem={preflightProblem} readback={matchingPreflight.readback_verified === true}
        digestOK={validDigest && !handoffDigestDiffers} pinned={!!handoff} zh={zh} label={label} />
      {matchingPreflight.ciphertext_sha256 && <p className="break-all">{zh ? '密文 SHA-256' : 'Ciphertext SHA-256'} <code>{matchingPreflight.ciphertext_sha256}</code></p>}
      {matchingPreflight.counts && <p>{zh
        ? `${matchingPreflight.counts.users ?? 0} 个用户 · ${matchingPreflight.counts.instances ?? 0} 个实例`
        : `${matchingPreflight.counts.users ?? 0} users · ${matchingPreflight.counts.instances ?? 0} instances`}</p>}
      {matchingPreflight.comparison && <TrialComparison value={matchingPreflight.comparison} counts={matchingPreflight.counts ?? {}} zh={zh} />}
      {matchingPreflight.team_backup && <TeamBackupSummary team={matchingPreflight.team_backup} counts={matchingPreflight.counts} zh={zh} />}
      {matchingPreflight.team_backups?.map((team) => <TeamBackupSummary key={team.team_id} team={team} zh={zh} />)}
      <InstanceContentReceipts items={matchingPreflight.instance_contents} zh={zh} />
      {!!matchingPreflight.instance_starts?.length && !handoffDigestDiffers &&
        <TrialRestoreStartChecks key={matchingPreflight.backup_id} instances={matchingPreflight.instance_starts} zh={zh} />}
      {matchingPreflight.hermes_history && <p>{zh
        ? `${matchingPreflight.hermes_history.messages} 条 Hermes 消息`
        : `${matchingPreflight.hermes_history.messages} Hermes messages`}</p>}
      {matchingPreflight.native_history && <p>{zh
        ? `${matchingPreflight.native_history.messages} 条 ${trialHistoryLabel[matchingPreflight.native_history.runtime]} 消息`
        : `${matchingPreflight.native_history.messages} ${trialHistoryLabel[matchingPreflight.native_history.runtime]} messages`}</p>}
      {matchingPreflight.workspace_files && <p>{zh
        ? `${matchingPreflight.workspace_files.entries} 项工作区内容`
        : `${matchingPreflight.workspace_files.entries} workspace entries`}</p>}
      {matchingPreflight.workspace_directory && <p className="break-all">
        {zh ? '工作区' : 'Workspace'} #{matchingPreflight.workspace_directory.instance_id} ·{' '}
        <code>{matchingPreflight.workspace_directory.relative_dir}</code>
      </p>}
    </div>}
    {task && !resetSucceeded && taskMatchesSelection && <div key={task.id} className="app-panel min-w-0 space-y-3 p-4 text-sm text-[var(--cm-text)]">
      <div role="status" className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <h2 className="text-base font-semibold text-[var(--cm-ink)]">{task.operation === 'reset_restore' ? label('reset_restore')
          : profile?.side === 'target' || (task.backup_id && task.backup_id !== task.id) ? (zh ? '恢复任务' : 'Restore task')
            : (zh ? '备份任务' : 'Backup task')}</h2>
        <Badge appearance="tint" color={running ? 'brand' : task.status === 'failed' ? 'danger' : 'success'}>{label(task.status)}</Badge>
        {!task.operation && task.status !== 'succeeded' && (!running || profile?.side !== 'target') && <span>{label(task.stage)}</span>}
      </div>
      {running && !task.operation && profile?.side === 'target' && <RestoreProgress stage={task.stage} progress={task.progress} label={label} zh={zh} />}
      {task.history_error && <p role="alert">{zh ? '任务记录写入失败，请保留任务编号。' : 'History write failed. Save the task ID.'}</p>}
      {task.started_ms && <p className="tabular-nums">{new Date(task.started_ms).toLocaleString(locale)}
        {task.finished_ms && ' · ' + ((task.finished_ms - task.started_ms) / 1000).toFixed(1) + ' s'}
        {!!task.archive_bytes && ' · ' + task.archive_bytes.toLocaleString(locale) + ' B'}</p>}
      {!!task.progress?.total && <p role="status" className="tabular-nums">
        {task.stage === 'verify_workspace_files' ? (zh ? '已复核工作区' : 'Workspaces verified')
          : task.stage === 'restore_workspace_files' ? (zh ? '已写入工作区' : 'Workspaces written')
          : (zh ? '已处理工作区' : 'Workspaces processed')} {task.progress.completed} / {task.progress.total}
        {!!task.progress.entries && ' · ' + task.progress.entries.toLocaleString(locale) + (zh ? ' 项' : ' entries')}
        {!!task.progress.bytes && ' · ' + task.progress.bytes.toLocaleString(locale) + ' B'}
        {task.progress.instance_id && ' · #' + task.progress.instance_id}
      </p>}
      {task.status === 'failed' && <MessageBar intent="error" layout="multiline" role="alert" className="max-w-4xl">
        <MessageBarBody>
          <MessageBarTitle>{zh ? '任务失败' : 'Task failed'}</MessageBarTitle>
          {profile?.side === 'target' && !task.operation
            ? <RestoreIssue code={task.error || 'failed'} stage={task.stage} zh={zh} label={label} />
            : task.error ? label(task.error) : label(task.stage)}
        </MessageBarBody>
      </MessageBar>}
      {task.backup_mode === 'selected' && <p>{zh ? '范围：选定账号和实例' : 'Scope: selected accounts and instances'}</p>}
      {task.team_backup && <TeamBackupSummary team={task.team_backup} counts={task.counts} zh={zh} />}
      {task.team_backups?.map((team) => <TeamBackupSummary key={team.team_id} team={team} zh={zh} />)}
      {task.backup_id && (profile?.side !== 'target' || task.backup_id !== backupID) &&
        <p className="break-words">{zh ? '备份 ID' : 'Backup ID'} <code>{task.backup_id}</code></p>}
      {exportHandoff && <div className="space-y-2">
        <button type="button" className="app-button-primary max-md:min-h-11" disabled={actionPending} onClick={() => void downloadDelivery()}>
          {transferring === 'download' ? (zh ? '正在下载交付包…' : 'Downloading delivery package…')
            : (zh ? '下载备份交付包' : 'Download backup delivery package')}
        </button>
        {!profile?.deferred_target && <details>
          <summary className={disclosure}>{zh ? '单独传输备份原件' : 'Transfer backup files separately'}</summary>
          <div className="space-y-2 py-1">
            <p className="break-all">{zh ? '请另行交付 ' : 'Deliver '}
              <code>{exportHandoff.backup_id}.trial</code>{zh ? ' 和 ' : ' and '}<code>{exportHandoff.backup_id}.receipt</code>
              {zh ? ' 到目标导入卷 ' : ' separately to the target import volume '}<code>{exportHandoff.target.artifact_claim}</code>{zh ? '。' : '.'}
            </p>
            <button type="button" className={button} disabled={actionPending}
              onClick={() => downloadTrialJson(`backup-trial-restore-${exportHandoff.backup_id}.json`, exportHandoff)}>
              {zh ? '下载恢复交接单' : 'Download restore handoff'}
            </button>
          </div>
        </details>}
      </div>}
      <RestoreChecks checks={task.restore_checks} zh={zh} />
      {task.readback_verified && (profile?.side !== 'target' || task.status === 'succeeded') && <p className="text-[var(--cm-success)]">
        {task.offsite ? (zh ? '本地备份校验通过' : 'Local backup verified') : (zh ? '独立读回校验通过' : 'Independent readback verified')}
      </p>}
      {task.offsite && <p><OffsiteStatus copy={task.offsite} /></p>}
      {restored && !resetPending && <div className="flex flex-wrap items-baseline gap-x-4 gap-y-1">
        <span className="font-semibold text-[var(--cm-success)]">{zh ? '数据已恢复' : 'Data restored'}</span>
        {profile?.target.runtime_activation && <span>{activation
          ? (zh ? '正在启用隔离运行入口' : 'Enabling isolated runtime')
          : (zh ? '隔离运行入口待启用' : 'Isolated runtime entry pending')}</span>}
        {task.counts && <span>{zh
          ? `${(task.counts.users ?? 0).toLocaleString('zh-CN')} 个用户 · ${(task.counts.instances ?? 0).toLocaleString('zh-CN')} 个实例`
          : `${(task.counts.users ?? 0).toLocaleString('en')} users · ${(task.counts.instances ?? 0).toLocaleString('en')} instances`}</span>}
      </div>}
      {(canActivate || activation) && <div className="space-y-2">
        <p className="break-all">{zh ? '启用备份' : 'Backup to enable'} <code>{task.backup_id}</code></p>
        <button type="button" className="app-button-primary max-md:min-h-11" aria-disabled={actionPending}
          onClick={() => void activateRuntime()}>
          {activation ? (zh ? '正在启用隔离运行入口…' : 'Enabling isolated runtime…')
            : (zh ? '启用隔离运行入口' : 'Enable isolated runtime')}
        </button>
      </div>}
      {activationError && sameRestoredArtifact && <p role="alert" className="text-[var(--cm-error)]">
        {activationError === 'team'
          ? (zh ? '启用前请确认所需的 Lite 运行池已就绪、共享卷已绑定，并已在目标配置可用的模型。'
            : 'Before enabling runtime, verify the required Lite pools, the shared volume, and an active target model.')
          : activationError === 'workspace'
          ? (zh ? '共享工作区卷未就绪。请在目标集群核对工作区卷的绑定状态和存储类。'
            : 'The shared workspace volume is unavailable. Check its binding and storage class on the target cluster.')
          : activationError === 'restore_target_migrations' || activationError === 'restore_target_migrations_unavailable' ? label(activationError)
          : activationError === 'reset' ? label('reset_pending')
          : activationError === 'rejected'
          ? (zh ? '无法启用隔离运行入口。请核对恢复结果和目标部署登记。' : 'Cannot enable the isolated runtime. Check the restore result and target Deployment registration.')
          : (zh ? '尚未确认隔离运行入口，请检查目标 Deployment 的滚动状态。' : 'The isolated runtime could not be verified. Check the target Deployment rollout.')}
      </p>}
      <InstanceContentReceipts items={task.instance_contents} zh={zh} />
      {task.hermes_history && <p>{zh
        ? `Hermes 对话 · ${task.hermes_history.sessions} 个会话 · ${task.hermes_history.messages} 条消息`
        : `Hermes history · ${task.hermes_history.sessions} sessions · ${task.hermes_history.messages} messages`}</p>}
      {task.native_history && <p>{zh
        ? `${trialHistoryLabel[task.native_history.runtime]} 对话 · ${task.native_history.sessions} 个会话 · ${task.native_history.messages} 条消息`
        : `${trialHistoryLabel[task.native_history.runtime]} history · ${task.native_history.sessions} sessions · ${task.native_history.messages} messages`}</p>}
      {task.workspace_files && <p>{zh
        ? `工作区文件 · ${task.workspace_files.entries} 项 · ${task.workspace_files.file_bytes.toLocaleString()} 字节`
        : `Workspace files · ${task.workspace_files.entries} entries · ${task.workspace_files.file_bytes.toLocaleString()} bytes`}</p>}
      {task.counts && <TrialBackupDetails counts={task.counts} restored={restored} summaryClassName={disclosure} />}
      <details>
        <summary className={disclosure}>{zh ? '任务编号与校验信息' : 'Task ID and verification'}</summary>
        <dl className="space-y-1 py-2">
          <div className="flex flex-wrap gap-x-2"><dt>{zh ? '任务 ID' : 'Task ID'}</dt><dd className="min-w-0 break-all font-mono">{task.id}</dd></div>
          {task.ciphertext_sha256 && <div className="flex flex-wrap gap-x-2">
            <dt>{zh ? '密文 SHA-256' : 'Ciphertext SHA-256'}</dt><dd className="min-w-0 break-all font-mono">{task.ciphertext_sha256}</dd>
          </div>}
        </dl>
      </details>
    </div>}
    {profile?.side === 'source' && profile.source.lite_site_snapshot_uid &&
      <TrialRetention revision={[task?.id, task?.status, task?.offsite?.status, revision, archiveRevision, checkVersion].join('/')} disabled={actionPending} onCleanup={refreshReadiness} />}
    {profile?.side === 'source' && profile.source.lite_site_snapshot_uid &&
      <section className="app-panel min-w-0 space-y-2 p-4" aria-label={zh ? '备份校验' : 'Backup integrity'}>
        <h2 className="text-base font-semibold">{zh ? '备份校验' : 'Backup integrity'}</h2>
        <TrialBackupSchedule verification ready={!actionPending} revision={[revision, archiveRevision].join('/')} onChecked={setCheckVersion} />
      </section>}
    {ready && profile?.side === 'target' && <TrialImports key={profile.revision + '/' + importRevision}
      revision={[task?.id, task?.status, revision, archiveRevision].join('/')} selected={backupID}
      disabled={actionPending} canCheck={!resetPending && !ready.restore_missing?.length}
      onHistory={id => historyRef.current?.showRestore(id)}
      onBusy={setManagingImport} onChange={invalidate => {
        if (invalidate && invalidate === backupID) clearHandoff();
        setArchiveRevision(n => n + 1);
      }} onSelect={(id, digest) => retryRestore({ backup_id: id, ciphertext_sha256: digest })} />}
    {ready?.archive_history && profile?.side === 'target' && <TrialArchives key={profile.revision} onSwitch={setSwitchTarget}
      revision={[importRevision, archiveRevision, revision].join('/')}
      disabled={actionPending || !!resetPending || !!ready.restore_missing?.length}
      onSelect={(id, digest) => retryRestore({ backup_id: id, ciphertext_sha256: digest })} />}
    {profile && <TrialHistory ref={historyRef} key={profile.side} source={profile.side === 'source'} onArchiveChange={() => setArchiveRevision(n => n + 1)} revision={[task?.id, task?.stage, task?.status, task?.offsite?.status, revision, checkVersion].join('/')}
      disabled={actionPending} label={label} retryRestore={retryRestore} onChange={deleted => {
        if (deleted) setTask(previous => previous?.id === deleted ? { ...previous, archive_deleted: true } : previous);
        refreshReadiness();
      }} download={entry => void downloadDelivery(entry)} />}
    {profile && <TrialAudit key={profile.side + profile.revision} revision={[task?.id, task?.status, revision, archiveRevision, checkVersion].join('/')} />}
  </section>;
}
