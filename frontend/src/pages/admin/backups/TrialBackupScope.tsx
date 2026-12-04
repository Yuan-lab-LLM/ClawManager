import { useEffect, useState } from 'react';
import { Button } from '@fluentui/react-components';
import { useI18n } from '../../../contexts/I18nContext';
import { interpolate, type Locale } from '../../../lib/i18n';
import api from '../../../services/api';
import TrialSessionHistoryPicker, { trialSessionLimit, type TrialSessionInventory } from './TrialSessionHistoryPicker';
import { trialHistoryLabel, type TrialHistoryRuntime, type TrialNativeSessionSource, type TrialSessionSource } from './trialHistoryRuntime';
import TrialWorkspacePicker, { type TrialWorkspaceSource } from './TrialWorkspacePicker';

type UserOption = { id: number; name: string; active_admin: boolean };
type InstanceChoice = { id: number; user_id: number };
type InstanceOption = InstanceChoice & { name: string; type: string; mode: string; owner_active_admin: boolean };
type PreparedContent = { user_id: number; instance_id: number; sha256: string; sessions?: number; relative_dir?: string };
type InstanceContentOption = TrialSessionSource & { runtime: TrialHistoryRuntime; mode: 'lite' | 'pro'; workspace?: TrialWorkspaceSource };
type InstanceContentSelection = TrialSessionSource & { runtime: TrialHistoryRuntime; session_ids?: string[]; relative_dir?: string };
type Options = {
  users: UserOption[];
  instances: InstanceOption[];
  next_user_id?: number;
  next_instance_id?: number;
  hermes_history?: PreparedContent;
  hermes_source?: TrialSessionSource;
  native_source?: TrialNativeSessionSource;
  workspace_files?: PreparedContent;
  workspace_source?: TrialWorkspaceSource;
  instance_contents?: InstanceContentOption[];
};

export type TrialBackupSelection = {
  mode: 'all' | 'selected';
  user_ids?: number[];
  instances?: InstanceChoice[];
  hermes_history_sha256?: string;
  hermes_sessions?: TrialSessionSource & { session_ids: string[] };
  native_sessions?: TrialNativeSessionSource & { session_ids: string[] };
  workspace_selection_sha256?: string;
  workspace_directory?: { user_id: number; instance_id: number; relative_dir: string };
  instance_contents?: InstanceContentSelection[];
};

const optionsRoute = '/admin/system-backup/trial/backup-options';
const selectionLimit = 256;
const button = 'app-button-secondary max-md:min-h-11';

const choicePagination = {
  users: { next: 'next_user_id', after: 'after_user' },
  instances: { next: 'next_instance_id', after: 'after_instance' },
} as const;
type ChoiceKind = keyof typeof choicePagination;

const choiceActions = {
  zh: {
    selectAccounts: '全选账号', clearAccounts: '清空账号选择',
    selectInstances: '全选实例', clearInstances: '清空实例选择',
    limit: '此列表超过 {limit} 项。请手动勾选，或选择「全部账号和实例」。',
  },
  en: {
    selectAccounts: 'Select all accounts', clearAccounts: 'Clear account selection',
    selectInstances: 'Select all instances', clearInstances: 'Clear instance selection',
    limit: 'This list exceeds {limit} items. Select items individually or choose “All accounts and instances.”',
  },
  ja: {
    selectAccounts: 'アカウントをすべて選択', clearAccounts: 'アカウントの選択を解除',
    selectInstances: 'インスタンスをすべて選択', clearInstances: 'インスタンスの選択を解除',
    limit: '一覧が {limit} 件を超えています。個別に選ぶか、「All accounts and instances」を選択してください。',
  },
  ko: {
    selectAccounts: '모든 계정 선택', clearAccounts: '계정 선택 해제',
    selectInstances: '모든 인스턴스 선택', clearInstances: '인스턴스 선택 해제',
    limit: '목록이 {limit}개를 초과합니다. 항목을 개별적으로 선택하거나 “All accounts and instances”를 선택하세요.',
  },
  de: {
    selectAccounts: 'Alle Konten auswählen', clearAccounts: 'Kontenauswahl aufheben',
    selectInstances: 'Alle Instanzen auswählen', clearInstances: 'Instanzauswahl aufheben',
    limit: 'Die Liste enthält mehr als {limit} Einträge. Wählen Sie einzeln aus oder wählen Sie „All accounts and instances“.',
  },
} satisfies Record<Locale, Record<'selectAccounts' | 'clearAccounts' | 'selectInstances' | 'clearInstances' | 'limit', string>>;

export default function TrialBackupScope({ disabled, onCreate }: {
  disabled: boolean;
  onCreate: (selection: TrialBackupSelection) => void;
}) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const actions = choiceActions[locale];
  const [options, setOptions] = useState<Options>();
  const [revision, setRevision] = useState(0);
  const [loading, setLoading] = useState(true);
  const [failed, setFailed] = useState(false);
  const [choiceLimit, setChoiceLimit] = useState<ChoiceKind>();
  const [mode, setMode] = useState<TrialBackupSelection['mode']>('selected');
  const [users, setUsers] = useState<UserOption[]>([]);
  const [instances, setInstances] = useState<InstanceOption[]>([]);
  const [includeHistory, setIncludeHistory] = useState(false);
  const [historySessions, setHistorySessions] = useState<string[]>([]);
  const [includeWorkspace, setIncludeWorkspace] = useState(false);
  const [workspaceDir, setWorkspaceDir] = useState('');
  const [contents, setContents] = useState<Record<number, InstanceContentSelection>>({});
  const [selectingContents, setSelectingContents] = useState(false);
  const [contentError, setContentError] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    api.get<Options>(optionsRoute, { signal: controller.signal })
      .then(({ data }) => { if (!controller.signal.aborted) setOptions(data); })
      .catch(() => { if (!controller.signal.aborted) setFailed(true); })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [revision]);

  async function loadChoices(kind: ChoiceKind, selectAll = false) {
    if (!options || loading || selectingContents) return;
    setFailed(false);
    setChoiceLimit(undefined);
    const { next, after } = choicePagination[kind];
    let result = options;
    let cursor: number | undefined = result[next];
    if (cursor && (!selectAll || result[kind].length < selectionLimit)) {
      setLoading(true);
      try {
        do {
          const { data }: { data: Options } = await api.get<Options>(optionsRoute, { params: { [after]: cursor } });
          if (data[next] !== undefined && data[next] <= cursor) throw new Error('Backup options cursor did not advance');
          result = kind === 'users'
            ? { ...result, users: [...result.users, ...data.users], next_user_id: data.next_user_id }
            : { ...result, instances: [...result.instances, ...data.instances], next_instance_id: data.next_instance_id };
          cursor = data[next];
        } while (selectAll && cursor && result[kind].length < selectionLimit);
        setOptions(result);
      } catch {
        setFailed(true);
        return;
      } finally {
        setLoading(false);
      }
    }
    if (!selectAll) return;
    if (result[next] || result[kind].length > selectionLimit) {
      setChoiceLimit(kind);
    } else if (kind === 'users') {
      setUsers(result.users);
    } else {
      setInstances(result.instances);
    }
  }

  const hasAdmin = users.some((user) => user.active_admin) || instances.some((instance) => instance.owner_active_admin);
  const history = options?.hermes_history;
  const nativeSource = options?.native_source;
  const historySource = nativeSource ?? options?.hermes_source;
  const historyRuntime = nativeSource?.runtime ?? 'hermes';
  const historyName = trialHistoryLabel[historyRuntime];
  const workspace = options?.workspace_files;
  const workspaceSource = options?.workspace_source;
  const inScope = (item?: TrialSessionSource) => !!item && (mode === 'all' ||
    instances.some((instance) => instance.id === item.instance_id && instance.user_id === item.user_id));
  const contentOptions = options?.instance_contents?.filter(inScope) ?? [];
  const selectedContents = contentOptions.map(({ instance_id }) => contents[instance_id])
    .filter((item) => item && (item.session_ids?.length || item.relative_dir));
  const ready = !!options && !disabled && !loading && !selectingContents && (mode === 'all' || hasAdmin);
  const usersTotal = new Set([...users.map((user) => user.id), ...instances.map((instance) => instance.user_id)]).size;
  const allUsersSelected = !!options && !options.next_user_id && users.length === options.users.length;
  const allInstancesSelected = !!options && !options.next_instance_id && instances.length === options.instances.length;

  function create() {
    if (!ready) return;
    onCreate({
      mode,
      ...(selectedContents.length > 0 && { instance_contents: selectedContents }),
      ...(mode === 'selected' && {
        user_ids: users.map((user) => user.id),
        instances: instances.map(({ id, user_id }) => ({ id, user_id })),
      }),
      ...(includeHistory && inScope(history) && { hermes_history_sha256: history?.sha256 }),
      ...(historySource && inScope(historySource) && historySessions.length > 0 && (nativeSource
        ? { native_sessions: { ...nativeSource, session_ids: historySessions } }
        : { hermes_sessions: { ...historySource, session_ids: historySessions } })),
      ...(includeWorkspace && inScope(workspace) && { workspace_selection_sha256: workspace?.sha256 }),
      ...(workspaceSource && inScope(workspaceSource) && workspaceDir && { workspace_directory: {
        user_id: workspaceSource.user_id, instance_id: workspaceSource.instance_id, relative_dir: workspaceDir,
      } }),
    });
  }

  function updateContent(option: InstanceContentOption, selection: Pick<InstanceContentSelection, 'session_ids' | 'relative_dir'>) {
    const { instance_id, user_id, runtime } = option;
    setContents((current) => ({ ...current, [instance_id]: { ...current[instance_id], instance_id, user_id, runtime, ...selection } }));
  }

  async function selectRegisteredContents() {
    setSelectingContents(true);
    setContentError(false);
    try {
      const selections = await Promise.all(contentOptions.map(async ({ instance_id, user_id, runtime, workspace }) => {
        const path = runtime === 'hermes' ? 'backup-history' : `backup-native-history/${runtime}`;
        const { data } = await api.get<TrialSessionInventory>(`/admin/system-backup/trial/${path}`, { params: { instance_id } });
        if (data.instance_id !== instance_id || data.user_id !== user_id || (data.runtime ?? 'hermes') !== runtime ||
            data.next || data.sessions.length > trialSessionLimit) throw new Error('selection requires individual session choices');
        return { instance_id, user_id, runtime, session_ids: data.sessions.map(({ id }) => id), relative_dir: workspace?.relative_root };
      }));
      setContents((current) => ({ ...current, ...Object.fromEntries(selections.map((item) => [item.instance_id, item])) }));
    } catch {
      setContentError(true);
    } finally {
      setSelectingContents(false);
    }
  }

  return <fieldset disabled={disabled} className="min-w-0 space-y-3 rounded-[var(--cm-radius-panel)] border border-[var(--cm-border-subtle)] p-3 text-sm text-[var(--cm-text)]">
    <legend className="px-1 font-medium">{zh ? '备份内容' : 'Backup contents'}</legend>
    {loading && <p role="status">{zh ? '正在读取可选内容…' : 'Loading available content…'}</p>}
    {failed && <div className="flex flex-wrap items-center gap-2">
      <p role="alert">{zh ? '无法读取可选内容。' : 'Cannot load available content.'}</p>
      {!options && <button type="button" className={button} onClick={() => {
        setFailed(false);
        setLoading(true);
        setRevision((value) => value + 1);
      }}>{zh ? '重试' : 'Retry'}</button>}
    </div>}
    {options && <>
      <label className="mr-4 inline-flex items-center gap-1">
        <input type="radio" name="trial-backup-scope" checked={mode === 'selected'} onChange={() => setMode('selected')} />
        {zh ? '选择账号和实例' : 'Select accounts and instances'}
      </label>
      <label className="inline-flex items-center gap-1">
        <input type="radio" name="trial-backup-scope" checked={mode === 'all'} onChange={() => setMode('all')} />
        {zh ? '全部账号和实例' : 'All accounts and instances'}
      </label>
      {mode === 'selected' && <>
        <p>{zh ? '选择实例会一并备份归属账号和配额。选定范围需包含一个启用的管理员。'
          : 'Selecting an instance includes its owner account and quota. Include an active administrator in the selection.'}</p>
        <div className="grid gap-3 md:grid-cols-2">
          <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h4 className="font-medium">{zh ? '账号' : 'Accounts'}</h4>
              {options.users.length > 0 && <Button type="button" appearance="secondary" size="small" className="max-md:!min-h-11"
                disabled={disabled} disabledFocusable={!disabled && (loading || selectingContents)}
                onClick={() => allUsersSelected ? setUsers([]) : void loadChoices('users', true)}>
                {allUsersSelected ? actions.clearAccounts : actions.selectAccounts}
              </Button>}
            </div>
            {choiceLimit === 'users' && <p role="alert">{interpolate(actions.limit, { limit: selectionLimit })}</p>}
            <div className="max-h-60 space-y-1 overflow-y-auto">
              {options.users.map((user) => {
                const checked = users.some((item) => item.id === user.id);
                return <label key={user.id} className="flex items-start gap-2">
                  <input type="checkbox" checked={checked} disabled={loading || selectingContents || (!checked && users.length >= selectionLimit)} onChange={() => setUsers(
                    (current) => checked ? current.filter((item) => item.id !== user.id) : [...current, user]
                  )} />
                  <span className="break-all">{user.name} #{user.id}{user.active_admin && (zh ? ' · 管理员' : ' · Administrator')}</span>
                </label>;
              })}
            </div>
            {options.next_user_id && <button type="button" className={button} disabled={loading || selectingContents} onClick={() => void loadChoices('users')}>
              {zh ? '更多账号' : 'More accounts'}
            </button>}
          </div>
          <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h4 className="font-medium">{zh ? '实例' : 'Instances'}</h4>
              {options.instances.length > 0 && <Button type="button" appearance="secondary" size="small" className="max-md:!min-h-11"
                disabled={disabled} disabledFocusable={!disabled && (loading || selectingContents)}
                onClick={() => allInstancesSelected ? setInstances([]) : void loadChoices('instances', true)}>
                {allInstancesSelected ? actions.clearInstances : actions.selectInstances}
              </Button>}
            </div>
            {choiceLimit === 'instances' && <p role="alert">{interpolate(actions.limit, { limit: selectionLimit })}</p>}
            <div className="max-h-60 space-y-1 overflow-y-auto">
              {options.instances.map((instance) => {
                const checked = instances.some((item) => item.id === instance.id);
                return <label key={instance.id} className="flex items-start gap-2">
                  <input type="checkbox" checked={checked} disabled={loading || selectingContents || (!checked && instances.length >= selectionLimit)} onChange={() => setInstances(
                    (current) => checked ? current.filter((item) => item.id !== instance.id) : [...current, instance]
                  )} />
                  <span className="break-all">{instance.name} #{instance.id} · {instance.type} {instance.mode} · {zh ? '账号' : 'Owner'} #{instance.user_id}</span>
                </label>;
              })}
            </div>
            {options.next_instance_id && <button type="button" className={button} disabled={loading || selectingContents} onClick={() => void loadChoices('instances')}>
              {zh ? '更多实例' : 'More instances'}
            </button>}
          </div>
        </div>
        <p role="status">{zh ? `已包括 ${usersTotal} 个账号和 ${instances.length} 个实例` : `Including ${usersTotal} accounts and ${instances.length} instances`}</p>
      </>}
      {history && <label className="flex items-start gap-2">
        <input type="checkbox" checked={includeHistory && inScope(history)} disabled={!inScope(history)}
          onChange={(event) => {
            setIncludeHistory(event.target.checked);
            if (event.target.checked) setHistorySessions([]);
          }} />
        <span>{zh ? `已准备的 Hermes 会话 · 实例 #${history.instance_id} · ${history.sessions} 场`
          : `Prepared Hermes history · Instance #${history.instance_id} · ${history.sessions} sessions`}</span>
      </label>}
      {historySource && (inScope(historySource)
        ? <TrialSessionHistoryPicker key={`${historyRuntime}/${historySource.user_id}/${historySource.instance_id}`}
            runtime={historyRuntime} source={historySource}
            selected={historySessions} disabled={includeHistory && inScope(history)} onChange={(ids) => {
              setIncludeHistory(false);
              setHistorySessions(ids);
            }} />
        : <p>{zh ? `勾选实例 #${historySource.instance_id} 后可选择 ${historyName} 会话。`
          : `Include instance #${historySource.instance_id} to select its ${historyName} sessions.`}</p>)}
      {workspace && <label className="flex items-start gap-2">
        <input type="checkbox" checked={includeWorkspace && inScope(workspace)} disabled={!inScope(workspace)}
          onChange={(event) => {
            setIncludeWorkspace(event.target.checked);
            if (event.target.checked) setWorkspaceDir('');
          }} />
        <span className="break-all">{zh ? `已准备的工作区目录 · 实例 #${workspace.instance_id}`
          : `Prepared workspace directory · Instance #${workspace.instance_id}`} · {workspace.relative_dir}</span>
      </label>}
      {workspaceSource && (inScope(workspaceSource)
        ? <TrialWorkspacePicker key={`${workspaceSource.user_id}/${workspaceSource.instance_id}/${workspaceSource.relative_root}`}
            source={workspaceSource} selected={workspaceDir} disabled={includeWorkspace && inScope(workspace)} zh={zh}
            onChange={(dir) => { setIncludeWorkspace(false); setWorkspaceDir(dir); }} />
        : <p>{zh ? `勾选实例 #${workspaceSource.instance_id} 后可选择工作区目录。`
          : `Include instance #${workspaceSource.instance_id} to select a workspace directory.`}</p>)}
      {options.instance_contents && <div className="space-y-2">
        <h4 className="font-medium">{zh ? '实例会话和工作区' : 'Instance sessions and workspaces'}</h4>
        <button type="button" className={button} disabled={!contentOptions.length || loading || selectingContents}
          onClick={() => void selectRegisteredContents()}>
          {zh ? '全选范围内已登记的内容' : 'Select all registered content in scope'}
        </button>
        {selectingContents && <p role="status">{zh ? '正在读取实例会话…' : 'Loading instance sessions…'}</p>}
        {contentError && <p role="alert">{zh ? '无法全选。请展开实例，核对会话数量并单独选择。'
          : 'Unable to select all. Expand each instance to check and select its sessions.'}</p>}
        {!contentOptions.length && <p>{zh ? '请先勾选实例或选择全部账号和实例。' : 'Select instances or include all accounts and instances.'}</p>}
        {contentOptions.map((option) => {
          const selected = contents[option.instance_id];
          return <details key={option.instance_id} className="rounded-[var(--cm-radius-panel)] border border-[var(--cm-border-subtle)] p-2">
            <summary className="cursor-pointer py-1 focus-visible:outline focus-visible:outline-2 focus-visible:outline-[var(--cm-focus)] max-md:min-h-11">
              {trialHistoryLabel[option.runtime]} {option.mode === 'pro' ? 'Pro' : 'Lite'} · #{option.instance_id}
              {selected && (zh ? ` · ${selected.session_ids?.length ?? 0} 场会话${selected.relative_dir ? ' · 已选目录' : ''}`
                : ` · ${selected.session_ids?.length ?? 0} sessions${selected.relative_dir ? ' · Directory selected' : ''}`)}
            </summary>
            <div className="mt-2 space-y-2">
              <TrialSessionHistoryPicker runtime={option.runtime} source={option} byInstance disabled={selectingContents}
                selected={selected?.session_ids ?? []} onChange={(ids) => updateContent(option, { session_ids: ids })} />
              {option.workspace && <TrialWorkspacePicker source={option.workspace} byInstance zh={zh} disabled={selectingContents}
                selected={selected?.relative_dir ?? ''} onChange={(dir) => updateContent(option, { relative_dir: dir })} />}
            </div>
          </details>;
        })}
      </div>}
      <button type="button" className="app-button-primary max-md:min-h-11" disabled={!ready} onClick={create}>
        {zh ? '创建所选备份' : 'Create selected backup'}
      </button>
    </>}
  </fieldset>;
}
