import { useEffect, useRef, useState } from 'react';
import { Button, Checkbox, Input, Radio, RadioGroup } from '@fluentui/react-components';
import { Checkmark16Regular } from '@fluentui/react-icons';
import { useI18n } from '../../../contexts/I18nContext';
import { interpolate, type Locale } from '../../../lib/i18n';
import TrialScopePreview, { PreviewLabel, type Preview } from './TrialScopePreview';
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
  selection_limit?: number;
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
  lite_site?: boolean;
  team_id?: number;
  team_ids?: number[];
  ai_gateway?: boolean;
  skill_hub?: boolean;
  resources?: boolean;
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
const defaultSelectionLimit = 256;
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
    limit: '此列表超过 {limit} 项。请手动勾选，或使用全部备份。',
    team: '团队 #{id}',
    liteContents: '所选 Lite 实例的会话和工作区会一起备份。创建前请停止这些实例。',
    includedTeam: '已包含团队 #{id}',
    teamScope: '包含整个团队的成员和实例、聊天与任务历史、共享文件。提交前请停止团队并登记共享卷快照。',
  },
  en: {
    selectAccounts: 'Select all accounts', clearAccounts: 'Clear account selection',
    selectInstances: 'Select all instances', clearInstances: 'Clear instance selection',
    limit: 'This list exceeds {limit} items. Select items individually or use the full backup scope.',
    team: 'Team #{id}',
    liteContents: 'Includes sessions and workspaces for the selected Lite instances. Stop these instances before creating the backup.',
    includedTeam: 'Includes team #{id}',
    teamScope: 'Includes the entire team’s members, instances, chat and task history, and shared files. Stop the team and register its shared volume snapshot before submitting.',
  },
  ja: {
    selectAccounts: 'アカウントをすべて選択', clearAccounts: 'アカウントの選択を解除',
    selectInstances: 'インスタンスをすべて選択', clearInstances: 'インスタンスの選択を解除',
    limit: '一覧が {limit} 件を超えています。個別に選ぶか、全体をバックアップしてください。',
    team: 'チーム #{id}',
    liteContents: '選択した Lite インスタンスのセッションとワークスペースを含みます。バックアップの作成前に対象インスタンスを停止してください。',
    includedTeam: 'チーム #{id} を含む',
    teamScope: 'チーム全体のメンバー、インスタンス、チャットとタスクの履歴、共有ファイルを含みます。実行前にチームを停止し、共有ボリュームのスナップショットを登録してください。',
  },
  ko: {
    selectAccounts: '모든 계정 선택', clearAccounts: '계정 선택 해제',
    selectInstances: '모든 인스턴스 선택', clearInstances: '인스턴스 선택 해제',
    limit: '목록이 {limit}개를 초과합니다. 항목을 개별적으로 선택하거나 전체를 백업하세요.',
    team: '팀 #{id}',
    liteContents: '선택한 Lite 인스턴스의 세션과 작업 공간을 함께 백업합니다. 백업을 만들기 전에 해당 인스턴스를 중지하세요.',
    includedTeam: '팀 #{id} 포함',
    teamScope: '팀 전체의 멤버, 인스턴스, 채팅과 작업 기록, 공유 파일이 포함됩니다. 제출 전에 팀을 중지하고 공유 볼륨 스냅샷을 등록하세요.',
  },
  de: {
    selectAccounts: 'Alle Konten auswählen', clearAccounts: 'Kontenauswahl aufheben',
    selectInstances: 'Alle Instanzen auswählen', clearInstances: 'Instanzauswahl aufheben',
    limit: 'Die Liste enthält mehr als {limit} Einträge. Wählen Sie einzelne Einträge aus oder sichern Sie den gesamten Umfang.',
    team: 'Team #{id}',
    liteContents: 'Sichert Sitzungen und Arbeitsbereiche der ausgewählten Lite-Instanzen. Stoppen Sie diese Instanzen vor der Sicherung.',
    includedTeam: 'Team #{id} ist enthalten',
    teamScope: 'Umfasst die Mitglieder, Instanzen, Chat- und Aufgabenverläufe sowie die freigegebenen Dateien des gesamten Teams. Stoppen Sie zuerst das Team und registrieren Sie den Snapshot des gemeinsam genutzten Volumes.',
  },
} satisfies Record<Locale, Record<string, string>>;

const catalogScopeLabels = {
  zh: { selected: '自选备份内容', all: '全部可备份内容', gateway: '已包含 AI 网关', skillHub: '已包含 Skill Hub', admin: '将包含一个启用的本地管理员。', owners: '将包含技能所有者和发布者的账号。' },
  en: { selected: 'Choose backup contents', all: 'All available content', gateway: 'Includes AI Gateway', skillHub: 'Includes Skill Hub', admin: 'Includes one active local administrator.', owners: 'Includes the accounts of skill owners and publishers.' },
  ja: { selected: '内容を選択', all: 'バックアップ可能なすべての内容', gateway: 'AI Gateway を含む', skillHub: 'Skill Hub を含む', admin: '有効なローカル管理者を 1 人含みます。', owners: 'スキルの所有者と公開者のアカウントを含みます。' },
  ko: { selected: '백업 내용 선택', all: '백업 가능한 모든 콘텐츠', gateway: 'AI Gateway 포함', skillHub: 'Skill Hub 포함', admin: '활성 로컬 관리자 한 명이 포함됩니다.', owners: '스킬 소유자와 게시자의 계정이 포함됩니다.' },
  de: { selected: 'Inhalte auswählen', all: 'Alle sicherbaren Inhalte', gateway: 'AI Gateway enthalten', skillHub: 'Skill Hub enthalten', admin: 'Enthält ein aktives lokales Administratorkonto.', owners: 'Enthält die Konten der Skill-Eigentümer und der veröffentlichenden Personen.' },
};

const resourceScopeLabels = {
  zh: { label: '平台资源管理', included: '已包含平台资源管理', help: '出站例外随对应的账号和实例一起备份。恢复后的规则初始为停用。' },
  en: { label: 'Platform resources', included: 'Includes platform resources', help: 'Egress exceptions follow the selected accounts and instances. Restored rules are initially disabled.' },
  ja: { label: 'プラットフォームリソース', included: 'プラットフォームリソースを含む', help: '送信例外は対象のアカウントとインスタンスに含まれます。復元直後のルールは無効です。' },
  ko: { label: '플랫폼 리소스', included: '플랫폼 리소스 포함', help: '송신 예외는 해당 계정 및 인스턴스와 함께 백업됩니다. 복원된 규칙은 처음에 비활성 상태입니다.' },
  de: { label: 'Plattformressourcen', included: 'Plattformressourcen enthalten', help: 'Ausnahmen für ausgehende Verbindungen folgen den ausgewählten Konten und Instanzen. Wiederhergestellte Regeln sind zunächst deaktiviert.' },
};

const choicePageSize = 50;

function BackupChoices<T extends { id: number }>({ entries, selected, limit, disabled, searchLabel, label, onChange }: {
  entries: T[];
  selected: Set<number>;
  limit: number;
  disabled: boolean;
  searchLabel: string;
  label: (entry: T) => string;
  onChange: (entry: T, checked: boolean) => void;
}) {
  const { locale, t } = useI18n();
  const [query, setQuery] = useState('');
  const [page, setPage] = useState(0);
  const words = query.trim().toLocaleLowerCase(locale);
  const filtered = words ? entries.filter((entry) => label(entry).toLocaleLowerCase(locale).includes(words)) : entries;
  const pageCount = Math.max(1, Math.ceil(filtered.length / choicePageSize));
  const currentPage = Math.min(page, pageCount - 1);

  return <>
    {(entries.length > choicePageSize || query) && <Input className="w-full max-md:min-h-11" aria-label={searchLabel}
      placeholder={t('common.search')} value={query} onChange={(_, { value }) => { setQuery(value); setPage(0); }} />}
    <div key={currentPage} className="max-h-60 space-y-1 overflow-y-auto">
      {filtered.slice(currentPage * choicePageSize, (currentPage + 1) * choicePageSize).map((entry) => {
        const checked = selected.has(entry.id);
        const text = label(entry);
        return <label key={entry.id} className="flex items-start gap-2">
          <input type="checkbox" checked={checked} disabled={disabled || (!checked && selected.size >= limit)}
            onChange={() => onChange(entry, !checked)} />
          <span className="min-w-0 truncate" title={text}>{text}</span>
        </label>;
      })}
      {query && filtered.length === 0 && <p role="status">{locale === 'zh' ? '没有匹配项。' : 'No matches.'}</p>}
    </div>
    {pageCount > 1 && <div className="flex flex-wrap items-center gap-2">
      <Button size="small" className="max-md:!min-h-11" disabled={currentPage === 0}
        onClick={() => setPage(currentPage - 1)}>{t('securityCenter.pagination.prev')}</Button>
      <span aria-live="polite">{currentPage + 1} / {pageCount}</span>
      <Button size="small" className="max-md:!min-h-11" disabled={currentPage + 1 === pageCount}
        onClick={() => setPage(currentPage + 1)}>{t('securityCenter.pagination.next')}</Button>
    </div>}
  </>;
}

export default function TrialBackupScope({ disabled, teamID, teamIDs, liteSiteRegistered, gatewayRegistered, skillHubRegistered, resourcesRegistered, reason, onCancel, onCreate }: {
  disabled: boolean;
  teamID?: number;
  teamIDs?: number[];
  liteSiteRegistered?: boolean;
  gatewayRegistered?: boolean;
  skillHubRegistered?: boolean;
  resourcesRegistered?: boolean;
  reason: (code: string) => string;
  onCancel: () => void;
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
  const [mode, setMode] = useState<TrialBackupSelection['mode']>('all');
  const firstScope = useRef<HTMLInputElement>(null);
  const [selectedTeamIDs, setSelectedTeamIDs] = useState<number[]>([]);
  const [selectedGateway, setSelectedGateway] = useState(false);
  const [selectedSkillHub, setSelectedSkillHub] = useState(false);
  const [selectedResources, setSelectedResources] = useState(false);
  const [users, setUsers] = useState<UserOption[]>([]);
  const [instances, setInstances] = useState<InstanceOption[]>([]);
  const [includeHistory, setIncludeHistory] = useState(false);
  const [historySessions, setHistorySessions] = useState<string[]>([]);
  const [includeWorkspace, setIncludeWorkspace] = useState(false);
  const [workspaceDir, setWorkspaceDir] = useState('');
  const [contents, setContents] = useState<Record<number, InstanceContentSelection>>({});
  const [selectingContents, setSelectingContents] = useState(false);
  const [contentError, setContentError] = useState(false);
  const selectionLimit = options?.selection_limit ?? defaultSelectionLimit;

  useEffect(() => { firstScope.current?.focus(); }, []);

  useEffect(() => {
    const controller = new AbortController();
    api.get<Options>(optionsRoute, {
      signal: controller.signal, params: liteSiteRegistered ? { lite_site: true } : undefined,
    })
      .then(({ data }) => { if (!controller.signal.aborted) setOptions(data); })
      .catch(() => { if (!controller.signal.aborted) setFailed(true); })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [revision, liteSiteRegistered]);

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
          const { data }: { data: Options } = await api.get<Options>(optionsRoute, {
            params: { [after]: cursor, ...(liteSiteRegistered && { lite_site: true }) },
          });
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
    (mode === 'selected' && instances.some((instance) => instance.id === item.instance_id && instance.user_id === item.user_id)));
  const contentOptions = options?.instance_contents?.filter(inScope) ?? [];
  const selectedContents = contentOptions.map(({ instance_id }) => contents[instance_id])
    .filter((item) => item && (item.session_ids?.length || item.relative_dir));
  const registeredTeamIDs = teamIDs ?? (teamID === undefined ? [] : [teamID]);
  const includedTeamIDs = registeredTeamIDs.filter((id) => mode === 'all' || selectedTeamIDs.includes(id));
  const teamCount = includedTeamIDs.length;
  const includeTeam = teamCount > 0;
  const includeGateway = gatewayRegistered === true && (mode === 'all' || selectedGateway);
  const includeSkillHub = skillHubRegistered === true && (mode === 'all' || selectedSkillHub);
  const includeResources = resourcesRegistered === true && (mode === 'all' || selectedResources);
  const hasCatalog = includeGateway || includeSkillHub || includeResources;
  const catalogsOnly = mode === 'selected' && hasCatalog && !includeTeam && users.length + instances.length === 0;
  const localeLanguage = locale.split('-')[0] as keyof typeof catalogScopeLabels;
  const catalogLabels = catalogScopeLabels[localeLanguage] ?? catalogScopeLabels.en;
  const resourcesLabels = resourceScopeLabels[localeLanguage] ?? resourceScopeLabels.en;
  const ready = !disabled && !selectingContents && (
    (mode === 'all' && liteSiteRegistered) || (!!options && !loading && (mode === 'all' || hasAdmin || includeTeam || catalogsOnly))
  );
  const usersTotal = new Set([...users.map((user) => user.id), ...instances.map((instance) => instance.user_id)]).size;
  const allUsersSelected = !!options && !options.next_user_id && users.length === options.users.length;
  const allInstancesSelected = !!options && !options.next_instance_id && instances.length === options.instances.length;
  const selectedUsers = new Set(users.map(({ id }) => id));
  const selectedInstances = new Set(instances.map(({ id }) => id));

  async function allSessions(runtime: TrialHistoryRuntime, item: TrialSessionSource) {
    const path = runtime === 'hermes' ? 'backup-history' : `backup-native-history/${runtime}`;
    const { data } = await api.get<TrialSessionInventory>(`/admin/system-backup/trial/${path}`, { params: { instance_id: item.instance_id } });
    if (data.instance_id !== item.instance_id || data.user_id !== item.user_id || (data.runtime ?? 'hermes') !== runtime ||
        data.next || data.sessions.length > trialSessionLimit) throw new Error('selection requires individual session choices');
    return data.sessions.map(({ id }) => id);
  }

  async function allInstanceContents() {
    return Promise.all(contentOptions.map(async ({ instance_id, user_id, runtime, workspace }) => ({
      instance_id, user_id, runtime,
      session_ids: await allSessions(runtime, { user_id, instance_id }),
      relative_dir: workspace?.relative_root,
    })));
  }

  const selectionKey = JSON.stringify([mode, includedTeamIDs, includeGateway, includeSkillHub, includeResources,
    users.map(user => user.id), instances.map(item => item.id), includeHistory, historySessions,
    includeWorkspace, workspaceDir, selectedContents]);
  const [checked, setChecked] = useState<{ key: string; result: Preview }>();
  const preview = checked?.key === selectionKey ? checked.result : undefined;
  const [previewing, setPreviewing] = useState(false);
  const request = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => request.current?.abort(), []);

  async function create(checkOnly = false) {
    if (!ready) return;
    let chosenContents = selectedContents;
    let chosenSessions = historySessions;
    let chosenWorkspace = workspaceDir;
    if (mode === 'all') {
      setSelectingContents(true);
      setContentError(false);
      try {
        [chosenContents, chosenSessions] = await Promise.all([
          allInstanceContents(), historySource ? allSessions(historyRuntime, historySource) : Promise.resolve([]),
        ]);
        chosenWorkspace = workspaceSource?.relative_root ?? '';
      } catch {
        setContentError(true);
        return;
      } finally {
        setSelectingContents(false);
      }
    }
    chosenContents = chosenContents.filter((item) => item.session_ids?.length || item.relative_dir);
    const selection: TrialBackupSelection = {
      mode,
      ...(includeTeam && (teamID === undefined ? { team_ids: includedTeamIDs } : { team_id: teamID })),
      ...(includeGateway && { ai_gateway: true }),
      ...(includeSkillHub && { skill_hub: true }),
      ...(includeResources && { resources: true }),
      ...(chosenContents.length > 0 && { instance_contents: chosenContents }),
      ...(mode === 'selected' && {
        ...(liteSiteRegistered && !catalogsOnly && { lite_site: true }),
        user_ids: users.map((user) => user.id),
        instances: instances.map(({ id, user_id }) => ({ id, user_id })),
      }),
      ...((mode === 'all' ? !historySource : includeHistory) && inScope(history) && { hermes_history_sha256: history?.sha256 }),
      ...(historySource && inScope(historySource) && chosenSessions.length > 0 && (nativeSource
        ? { native_sessions: { ...nativeSource, session_ids: chosenSessions } }
        : { hermes_sessions: { ...historySource, session_ids: chosenSessions } })),
      ...((mode === 'all' ? !workspaceSource : includeWorkspace) && inScope(workspace) && { workspace_selection_sha256: workspace?.sha256 }),
      ...(workspaceSource && inScope(workspaceSource) && chosenWorkspace && { workspace_directory: {
        user_id: workspaceSource.user_id, instance_id: workspaceSource.instance_id, relative_dir: chosenWorkspace,
      } }),
    };
    if (!checkOnly) return onCreate(selection);
    const controller = new AbortController();
    request.current = controller;
    setPreviewing(true);
    setChecked(undefined);
    try {
      const { data } = await api.post<Preview>('/admin/system-backup/trial/backups/preview', selection,
        { signal: controller.signal, timeout: 50_000 });
      if (!controller.signal.aborted) setChecked({ key: selectionKey, result: data?.counts || data?.blocker ? data : { blocker: 'request' } });
    } catch {
      if (!controller.signal.aborted) setChecked({ key: selectionKey, result: { blocker: 'request' } });
    } finally {
      if (!controller.signal.aborted) setPreviewing(false);
    }
  }

  function updateContent(option: InstanceContentOption, selection: Pick<InstanceContentSelection, 'session_ids' | 'relative_dir'>) {
    const { instance_id, user_id, runtime } = option;
    setContents((current) => ({ ...current, [instance_id]: { ...current[instance_id], instance_id, user_id, runtime, ...selection } }));
  }

  async function selectRegisteredContents() {
    setSelectingContents(true);
    setContentError(false);
    try {
      const selections = await allInstanceContents();
      setContents((current) => ({ ...current, ...Object.fromEntries(selections.map((item) => [item.instance_id, item])) }));
    } catch {
      setContentError(true);
    } finally {
      setSelectingContents(false);
    }
  }

  const includedLabels = mode === 'all' ? [
    ...includedTeamIDs.map((id) => interpolate(actions.includedTeam, { id })),
    ...(includeGateway ? [catalogLabels.gateway] : []),
    ...(includeSkillHub ? [catalogLabels.skillHub] : []),
    ...(includeResources ? [resourcesLabels.included] : []),
  ] : [];
  const scopeChoice = 'min-w-0 rounded-[var(--cm-radius-control)] border px-2 py-1.5 max-md:min-h-11';

  return <fieldset id="trial-backup-scope" disabled={disabled || previewing} onKeyDown={(event) => {
    if (event.key === 'Escape' && !event.defaultPrevented && !disabled && !selectingContents) onCancel();
  }} className="m-0 min-w-0 max-w-4xl space-y-4 rounded-[var(--cm-radius-panel)] border border-[var(--cm-border-subtle)] p-4 text-sm text-[var(--cm-text)]">
    <legend className="px-1 text-base font-semibold text-[var(--cm-ink)]">{zh ? '备份内容' : 'Backup contents'}</legend>
    <RadioGroup aria-label={zh ? '备份范围' : 'Backup scope'} layout="horizontal" className="!grid grid-cols-1 gap-2 sm:grid-cols-2" value={mode} disabled={selectingContents}
      onChange={(_, { value }) => {
        if (value === 'selected' || value === 'all') setMode(value);
      }}>
      {(['all', 'selected'] as const).map((value) => <Radio key={value}
        ref={value === 'all' ? firstScope : undefined} value={value} label={catalogLabels[value]}
        className={`${scopeChoice} ${mode === value
          ? 'border-[var(--cm-focus)] bg-[var(--cm-selected)] font-semibold'
          : 'border-[var(--cm-border)] bg-[var(--cm-surface)]'}`} />)}
    </RadioGroup>
    {mode === 'all' && (liteSiteRegistered || includedLabels.length > 0) &&
      <div className="space-y-3 rounded-[var(--cm-radius-panel)] bg-[var(--cm-subtle)] px-4 py-3">
        {liteSiteRegistered && <p className="font-semibold text-[var(--cm-ink)]">{zh
          ? '一个交付包包含全部账号、Lite 实例及其会话和工作区。'
          : 'One delivery package includes all accounts, Lite instances, and their sessions and workspaces.'}</p>}
        {includedLabels.length > 0 && <ul className="grid gap-x-4 gap-y-2 sm:grid-cols-2">
          {includedLabels.map((label) => <li key={label} className="flex items-start gap-2">
            <Checkmark16Regular aria-hidden="true" className="mt-0.5 shrink-0 text-[var(--cm-primary)]" />
            <span>{label}</span>
          </li>)}
        </ul>}
        {includedLabels.length > 0 && includeTeam && <p className="border-t border-[var(--cm-border-subtle)] pt-3 text-[var(--cm-muted)]">
          {actions.teamScope}
        </p>}
      </div>}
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
      {mode === 'selected' && <>
        {!catalogsOnly && <p>{includeTeam ? (zh ? '选择实例会一并备份归属账号和配额。备份包会包含一个启用的本地管理员。'
          : 'Selecting an instance includes its owner account and quota. The backup includes an active local administrator.')
          : hasCatalog ? (zh ? '选择实例会一并备份归属账号和配额。组合范围需包含一个启用的本地管理员。'
            : 'Selecting an instance includes its owner account and quota. Include an active local administrator in the selection.')
          : zh ? '选择实例会一并备份归属账号和配额。选定范围需包含一个启用的管理员。'
          : 'Selecting an instance includes its owner account and quota. Include an active administrator in the selection.'}</p>}
        {liteSiteRegistered && <p>{actions.liteContents}</p>}
        <div className="grid gap-3 md:grid-cols-2">
          <div className="min-w-0 space-y-2 rounded-[var(--cm-radius-panel)] border border-[var(--cm-border-subtle)] p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h4 className="font-medium">{zh ? '账号' : 'Accounts'}</h4>
              {options.users.length > 0 && <Button type="button" appearance="secondary" size="small" className="max-md:!min-h-11"
                disabled={disabled} disabledFocusable={!disabled && (loading || selectingContents)}
                onClick={() => allUsersSelected ? setUsers([]) : void loadChoices('users', true)}>
                {allUsersSelected ? actions.clearAccounts : actions.selectAccounts}
              </Button>}
            </div>
            {choiceLimit === 'users' && <p role="alert">{interpolate(actions.limit, { limit: selectionLimit })}</p>}
            <BackupChoices entries={options.users} selected={selectedUsers} limit={selectionLimit} disabled={loading || selectingContents}
              searchLabel={zh ? '筛选已加载的账号' : 'Filter loaded accounts'}
              label={(user) => `${user.name} #${user.id}${user.active_admin ? (zh ? ' · 管理员' : ' · Administrator') : ''}`}
              onChange={(user, checked) => setUsers((current) => checked ? [...current, user] : current.filter((item) => item.id !== user.id))} />
            {options.next_user_id && <button type="button" className={button} disabled={loading || selectingContents} onClick={() => void loadChoices('users')}>
              {zh ? '更多账号' : 'More accounts'}
            </button>}
          </div>
          <div className="min-w-0 space-y-2 rounded-[var(--cm-radius-panel)] border border-[var(--cm-border-subtle)] p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h4 className="font-medium">{zh ? '实例' : 'Instances'}</h4>
              {options.instances.length > 0 && <Button type="button" appearance="secondary" size="small" className="max-md:!min-h-11"
                disabled={disabled} disabledFocusable={!disabled && (loading || selectingContents)}
                onClick={() => allInstancesSelected ? setInstances([]) : void loadChoices('instances', true)}>
                {allInstancesSelected ? actions.clearInstances : actions.selectInstances}
              </Button>}
            </div>
            {choiceLimit === 'instances' && <p role="alert">{interpolate(actions.limit, { limit: selectionLimit })}</p>}
            <BackupChoices entries={options.instances} selected={selectedInstances} limit={selectionLimit} disabled={loading || selectingContents}
              searchLabel={zh ? '筛选已加载的实例' : 'Filter loaded instances'}
              label={(instance) => `${instance.name} #${instance.id} · ${instance.type} ${instance.mode} · ${zh ? '账号' : 'Owner'} #${instance.user_id}`}
              onChange={(instance, checked) => setInstances((current) => checked ? [...current, instance] : current.filter((item) => item.id !== instance.id))} />
            {options.next_instance_id && <button type="button" className={button} disabled={loading || selectingContents} onClick={() => void loadChoices('instances')}>
              {zh ? '更多实例' : 'More instances'}
            </button>}
          </div>
        </div>
        {registeredTeamIDs.length > 0 && <div>
          <div className="flex flex-wrap gap-x-4">
            {registeredTeamIDs.map((id) => <Checkbox key={id} className="max-md:min-h-11" label={interpolate(actions.team, { id })}
              checked={includedTeamIDs.includes(id)} disabled={loading || selectingContents}
              onChange={(_, { checked }) => setSelectedTeamIDs((current) =>
                checked === true ? [...current, id] : current.filter((selected) => selected !== id)
              )} />)}
          </div>
          {includeTeam && <p>{actions.teamScope}</p>}
        </div>}
        {gatewayRegistered && <Checkbox className="max-md:min-h-11" label={zh ? 'AI 网关' : 'AI Gateway'}
          checked={includeGateway} disabled={loading || selectingContents}
          onChange={(_, { checked }) => setSelectedGateway(checked === true)} />}
        {skillHubRegistered && <div>
          <Checkbox className="max-md:min-h-11" label="Skill Hub"
            checked={includeSkillHub} disabled={loading || selectingContents}
            onChange={(_, { checked }) => setSelectedSkillHub(checked === true)} />
          {includeSkillHub && <p>{catalogLabels.owners}</p>}
        </div>}
        {resourcesRegistered && <div>
          <Checkbox className="max-md:min-h-11" label={resourcesLabels.label}
            checked={includeResources} disabled={loading || selectingContents}
            onChange={(_, { checked }) => setSelectedResources(checked === true)} />
          {includeResources && <p>{resourcesLabels.help}</p>}
        </div>}
        <p role="status">{catalogsOnly ? catalogLabels.admin : includeTeam
          ? (zh ? `已选 ${usersTotal} 个账号、${instances.length} 个实例和 ${teamCount} 个团队`
            : `Selected ${usersTotal} ${usersTotal === 1 ? 'account' : 'accounts'}, ${instances.length} ${instances.length === 1 ? 'instance' : 'instances'}, and ${teamCount} ${teamCount === 1 ? 'team' : 'teams'}`)
          : (zh ? `已包括 ${usersTotal} 个账号和 ${instances.length} 个实例` : `Including ${usersTotal} accounts and ${instances.length} instances`)}</p>
      </>}
      {mode === 'selected' && <>{history && <label className="flex items-start gap-2">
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
      </div>}</>}
    </>}
    {mode === 'all' && contentError && <p role="alert">{zh ? '无法读取全部实例会话。请重试，或在自选范围中核对会话。'
      : 'Unable to read all instance sessions. Retry or review the sessions in the custom scope.'}</p>}
    {preview && <TrialScopePreview preview={preview} reason={reason} />}
    <div className="flex flex-wrap justify-end gap-2 border-t border-[var(--cm-border-subtle)] pt-3">
      <Button type="button" appearance="secondary" className="max-md:!min-h-11" disabled={selectingContents} onClick={onCancel}>
        {zh ? '取消' : 'Cancel'}
      </Button>
      <Button type="button" className="max-md:!min-h-11" disabled={!ready || previewing}
        onClick={() => void create(true)}><PreviewLabel pending={previewing} /></Button>
      <Button type="button" appearance="primary" className="max-md:!min-h-11" disabled={!ready || previewing || !!preview?.blocker} onClick={() => void create()}>
        {zh ? '创建备份' : 'Create backup'}
      </Button>
    </div>
  </fieldset>;
}
