import { useState } from 'react';
import { Badge, Button, Checkbox, MessageBar, MessageBarBody, Spinner } from '@fluentui/react-components';
import { useMutation, useQuery } from '@tanstack/react-query';
import { isAxiosError } from 'axios';
import { Link } from 'react-router-dom';
import UserLayout from '../../components/UserLayout';
import { useI18n } from '../../contexts/I18nContext';
import { useAuthStore } from '../../stores/authStore';
import { instanceService } from '../../services/instanceService';
import { canOpenRestoredSessionDirectly, getTrialRuntimeResult, restoredInstanceURL, type TrialRestoredInstance, type TrialRestoredSession } from '../../services/trialRuntimeResult';

const textLink = 'inline-flex min-w-0 max-w-full items-center text-[var(--cm-primary)] underline underline-offset-2 max-md:min-h-11';
const pageSize = 8;
const pendingStates = new Set(['creating', 'starting', 'restarting', 'stopping', 'deleting', 'resetting', 'upgrading', 'recovering', 'migrating']);

type CheckedContent = 'history' | 'workspace';

function readVerification(key: string): CheckedContent[] {
  try {
    const value: unknown = JSON.parse(sessionStorage.getItem(key) || '[]');
    return Array.isArray(value) ? value.filter((entry): entry is CheckedContent => entry === 'history' || entry === 'workspace') : [];
  } catch {
    return [];
  }
}

function RestoredSessions({ instance, zh }: { instance: TrialRestoredInstance; zh: boolean }) {
  const sessions = instance.sessions ?? [];
  const groups = new Map<string, TrialRestoredSession[]>();
  for (const session of sessions) {
    const agent = instance.runtime === 'openclaw' ? session.agent ?? '' : '';
    const group = groups.get(agent);
    if (group) group.push(session);
    else groups.set(agent, [session]);
  }
  return <details className="text-sm">
    <summary className="cursor-pointer rounded-sm py-1 focus-visible:outline focus-visible:outline-2 focus-visible:outline-[var(--cm-focus)] max-md:py-3">
      {zh ? sessions.length + ' 场恢复会话' : sessions.length + (sessions.length === 1 ? ' restored session' : ' restored sessions')}
    </summary>
    <div className="space-y-3 pt-1">
      {[...groups].map(([agent, group]) => <div key={agent}>
        {instance.runtime === 'openclaw' && <p className="break-words font-semibold">{agent ? 'Agent ' + agent : (zh ? '未标注 Agent 的会话' : 'Sessions without an agent label')}</p>}
        <ul className="mt-1 space-y-1 pl-4">
          {group.map((session) => {
            const name = session.title || session.id;
            const direct = canOpenRestoredSessionDirectly(instance, session);
            return <li key={session.id} className="min-w-0 break-words">
              <Link className={textLink} to={restoredInstanceURL(instance.instance_id, { session: session.id })}>{name}</Link>
              {session.parent_id && <span className="ml-2 text-[var(--cm-muted)]">{zh ? '子会话' : 'Child session'}</span>}
              {!direct && <span className="ml-2 text-[var(--cm-muted)]">{zh ? '在工作台查看' : 'View in workbench'}</span>}
              {session.project_path && <div className="break-all text-[var(--cm-muted)]"><code>{session.project_path}</code></div>}
            </li>;
          })}
        </ul>
      </div>)}
    </div>
  </details>;
}

function RestoreInstanceCard({ instance, scope, userID, zh }: { instance: TrialRestoredInstance; scope: string; userID: number; zh: boolean }) {
  const { t } = useI18n();
  const id = instance.instance_id;
  const key = ['clawmanager:trial-verification', scope, userID, id].join(':');
  const [verified, setVerified] = useState(() => readVerification(key));
  const status = useQuery({
    queryKey: ['trial-runtime-instance-status', scope, userID, id],
    queryFn: ({ signal }) => instanceService.getInstanceStatus(id, signal),
    retry: false,
    refetchInterval: (query) => {
      const error = query.state.error;
      return isAxiosError(error) && [403, 404].includes(error.response?.status ?? 0) ? false : 5000;
    },
  });
  const current = status.data?.status;
  const start = useMutation({
    mutationFn: async () => {
      await instanceService.startInstance(id);
      return { previous: current, submittedAt: Date.now() };
    },
    onSettled: () => { void status.refetch(); },
  });
  const awaitingStartStatus = !!start.data && current === start.data.previous && status.dataUpdatedAt < start.data.submittedAt + 15_000;
  const starting = start.isPending || awaitingStartStatus || status.data?.availability === 'starting';
  const pending = starting || pendingStates.has(current ?? '');
  const ready = !status.isError && !pending && current === 'running' &&
    (status.data?.availability === 'available' || (status.data?.availability == null && status.data?.pod_status === 'Running'));
  const canStart = !status.isError && !pending && (current === 'stopped' || current === 'error');
  const stateText = status.isError ? (zh ? '状态读取失败' : 'Status unavailable')
    : starting ? (zh ? '正在启动' : 'Starting')
      : ready ? (zh ? '实例已就绪' : 'Instance ready')
        : current === 'running' ? (zh ? '等待运行入口就绪' : 'Waiting for runtime access')
          : current ? t('status.' + current) : t('common.loading');
  const startError = isAxiosError<{ error?: string }>(start.error) ? start.error.response?.data?.error : undefined;

  function toggleVerification(content: CheckedContent, checked: boolean) {
    const next = checked ? [...new Set([...verified, content])] : verified.filter((entry) => entry !== content);
    setVerified(next);
    try { sessionStorage.setItem(key, JSON.stringify(next)); } catch { /* Verification remains available without browser storage. */ }
  }

  const name = instance.name || instance.runtime;
  return <li className="app-panel min-w-0 space-y-3 p-4">
    <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1">
      <h2 className="flex min-w-0 max-w-full items-baseline gap-1 text-base font-semibold">
        <span className="truncate" title={name}>{name}</span>
        <span className="shrink-0">#{id}</span>
      </h2>
      <span className="text-sm text-[var(--cm-muted)]">{instance.runtime} · {instance.mode === 'pro' ? 'Pro' : 'Lite'}</span>
    </div>
    <div className="flex flex-wrap items-center gap-2" aria-live="polite">
      <Badge appearance="tint" color="success">{zh ? '数据已恢复' : 'Data restored'}</Badge>
      <Badge appearance="tint" color={ready ? 'success' : current === 'error' || status.isError ? 'danger' : 'informative'}>{stateText}</Badge>
    </div>
    <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
      {(canStart || starting || current === 'creating') && <Button appearance="primary" disabled={!canStart} onClick={() => start.mutate()} className="max-md:!min-h-11">
        {start.isPending && <Spinner size="tiny" className="mr-2" />}
        {zh ? '启动实例' : 'Start instance'}
      </Button>}
      {status.isError && <Button appearance="secondary" onClick={() => void status.refetch()} className="max-md:!min-h-11">{zh ? '重试状态检查' : 'Retry status check'}</Button>}
      <Link className={textLink} to={restoredInstanceURL(id)}>{zh ? '打开实例' : 'Open instance'}</Link>
      {instance.workspace_path && <Link className={textLink} to={restoredInstanceURL(id, { workspace: true })}>
        {zh ? '打开工作区（' + (instance.workspace_entries ?? 0) + ' 项）' : 'Open workspace (' + (instance.workspace_entries ?? 0) + ' entries)'}
      </Link>}
    </div>
    {start.isError && <MessageBar intent="error"><MessageBarBody>{startError || (zh ? '无法启动实例。请查看实例详情。' : 'Could not start the instance. Check the instance details.')}</MessageBarBody></MessageBar>}
    {!!instance.sessions?.length && <RestoredSessions instance={instance} zh={zh} />}
    {(!!instance.sessions?.length || instance.workspace_path) && <div className="flex flex-wrap gap-x-3 border-t border-[var(--cm-border-subtle)] pt-1">
      {!!instance.sessions?.length && <Checkbox className="max-md:!min-h-11" label={zh ? '历史会话已核对' : 'History verified'} checked={verified.includes('history')}
        disabled={!ready && !verified.includes('history')} onChange={(_, data) => toggleVerification('history', data.checked === true)} />}
      {instance.workspace_path && <Checkbox className="max-md:!min-h-11" label={zh ? '工作区已核对' : 'Workspace verified'} checked={verified.includes('workspace')}
        disabled={!ready && !verified.includes('workspace')} onChange={(_, data) => toggleVerification('workspace', data.checked === true)} />}
    </div>}
  </li>;
}

function RestoreInstanceList({ instances, scope, userID, zh }: { instances: TrialRestoredInstance[]; scope: string; userID: number; zh: boolean }) {
  const [page, setPage] = useState(0);
  const pageCount = Math.ceil(instances.length / pageSize);
  const activePage = Math.min(page, pageCount - 1);
  return <>
    <ul className="m-0 grid min-w-0 list-none gap-4 p-0 xl:grid-cols-2">
      {instances.slice(activePage * pageSize, (activePage + 1) * pageSize).map((instance) => (
        <RestoreInstanceCard key={instance.instance_id} instance={instance} scope={scope} userID={userID} zh={zh} />
      ))}
    </ul>
    {pageCount > 1 && <div className="flex flex-wrap items-center justify-end gap-2">
      <span aria-live="polite">{activePage + 1} / {pageCount}</span>
      <Button disabled={activePage === 0} onClick={() => setPage(activePage - 1)}>{zh ? '上一页' : 'Previous'}</Button>
      <Button disabled={activePage + 1 === pageCount} onClick={() => setPage(activePage + 1)}>{zh ? '下一页' : 'Next'}</Button>
    </div>}
  </>;
}

export default function TrialRestoreResultPage() {
  const { locale, t } = useI18n();
  const zh = locale.startsWith('zh');
  const title = zh ? '恢复结果' : 'Restore results';
  const userID = useAuthStore((state) => state.user?.id);
  const result = useQuery({ queryKey: ['trial-runtime-result', userID], queryFn: ({ signal }) => getTrialRuntimeResult(signal), enabled: !!userID, retry: false });
  const scope = result.data && (result.data.restore_run_id || result.data.backup_id);

  return <UserLayout title={title}>
    <section aria-label={title} className="space-y-4">
      {result.isPending && <p role="status">{t('common.loading')}</p>}
      {result.isError && <div role="alert" className="app-panel flex flex-wrap items-center gap-3 p-4">
        <p>{zh ? '无法读取恢复结果。' : 'Could not load the restore results.'}</p>
        <button type="button" className="app-button-secondary max-md:min-h-11" onClick={() => void result.refetch()}>{zh ? '重试' : 'Retry'}</button>
      </div>}
      {result.data?.instances.length === 0 && <p>{zh ? '当前账号没有可查看的恢复实例。' : 'There are no restored instances available to this account.'}</p>}
      {userID && scope && result.data && result.data.instances.length > 0 &&
        <RestoreInstanceList key={userID + ':' + scope} instances={result.data.instances} scope={scope} userID={userID} zh={zh} />}
    </section>
  </UserLayout>;
}
