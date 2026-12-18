import { useEffect, useId, useState } from 'react';
import { Button, Tooltip } from '@fluentui/react-components';
import { useI18n } from '../../../contexts/I18nContext';
import { interpolate, type Locale } from '../../../lib/i18n';
import api from '../../../services/api';
import { trialHistoryLabel, type TrialHistoryRuntime, type TrialSessionSource } from './trialHistoryRuntime';

type Session = { id: string; title: string };
export type TrialSessionInventory = TrialSessionSource & { runtime?: TrialHistoryRuntime; sessions: Session[]; next?: string };

export const trialSessionLimit = 64;
const button = 'app-button-secondary max-md:min-h-11';

type PickerCopy = {
  heading: string;
  loading: string;
  failed: string;
  retry: string;
  empty: string;
  related: string;
  more: string;
  selectAll: string;
  clear: string;
  count: string;
  overLimit: string;
};

const selectionText = {
  zh: {
    heading: '{runtime} 会话', loading: '正在读取会话…', failed: '无法读取会话。请检查源端采集配置后重试。',
    retry: '重试会话列表', empty: '此实例暂无可备份会话。', related: '恢复所需的关联会话会一并备份。', more: '更多会话',
    selectAll: '全选', clear: '取消全选', count: '已选 {count} 场', overLimit: '单次最多选择 {limit} 场，请手动勾选。',
  },
  en: {
    heading: '{runtime} sessions', loading: 'Loading sessions…', failed: 'Cannot load sessions. Check the source capture configuration and retry.',
    retry: 'Retry session list', empty: 'This instance has no sessions to back up.', related: 'Related sessions needed for restore are included.',
    more: 'More sessions', selectAll: 'Select all', clear: 'Clear selection', count: '{count} selected',
    overLimit: 'Select up to {limit} sessions manually for this backup.',
  },
  ja: {
    heading: '{runtime} セッション', loading: 'セッションを読み込み中…', failed: 'セッションを読み込めません。バックアップ元の収集設定を確認して再試行してください。',
    retry: 'セッション一覧を再読み込み', empty: 'バックアップできるセッションはありません。', related: '復元に必要な関連セッションもバックアップされます。',
    more: 'さらに表示', selectAll: 'すべて選択', clear: '選択を解除', count: '{count} 件選択済み',
    overLimit: '1 回のバックアップにつき最大 {limit} 件まで手動で選択してください。',
  },
  ko: {
    heading: '{runtime} 세션', loading: '세션을 불러오는 중…', failed: '세션을 불러올 수 없습니다. 원본 수집 설정을 확인하고 다시 시도하세요.',
    retry: '세션 목록 다시 불러오기', empty: '백업할 수 있는 세션이 없습니다.', related: '복원에 필요한 관련 세션도 함께 백업합니다.',
    more: '세션 더 보기', selectAll: '모두 선택', clear: '선택 해제', count: '{count}개 선택됨',
    overLimit: '한 번에 최대 {limit}개의 세션을 직접 선택하세요.',
  },
  de: {
    heading: '{runtime}-Sitzungen', loading: 'Sitzungen werden geladen…', failed: 'Sitzungen konnten nicht geladen werden. Prüfen Sie die Erfassungseinstellungen der Quelle und versuchen Sie es erneut.',
    retry: 'Sitzungsliste erneut laden', empty: 'Für diese Instanz sind keine Sitzungen zur Sicherung verfügbar.',
    related: 'Für die Wiederherstellung erforderliche zugehörige Sitzungen werden mitgesichert.', more: 'Weitere Sitzungen',
    selectAll: 'Alle auswählen', clear: 'Auswahl aufheben', count: '{count} ausgewählt',
    overLimit: 'Wählen Sie für diese Sicherung bis zu {limit} Sitzungen manuell aus.',
  },
} satisfies Record<Locale, PickerCopy>;

export default function TrialSessionHistoryPicker({ runtime, source, selected, onChange, disabled, byInstance = false }: {
  runtime: TrialHistoryRuntime;
  source: TrialSessionSource;
  selected: string[];
  onChange: (ids: string[]) => void;
  disabled: boolean;
  byInstance?: boolean;
}) {
  const { locale } = useI18n();
  const headingId = useId();
  const copy = selectionText[locale] ?? selectionText.en;
  const [sessions, setSessions] = useState<Session[]>([]);
  const [next, setNext] = useState<string>();
  const [request, setRequest] = useState({ after: '' });
  const [loading, setLoading] = useState(true);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    const resource = runtime === 'hermes' ? 'backup-history' : `backup-native-history/${runtime}`;
    api.get<TrialSessionInventory>(`/admin/system-backup/trial/${resource}`, {
      signal: controller.signal,
      params: { ...(request.after && { after: request.after }), ...(byInstance && { instance_id: source.instance_id }) },
    }).then(({ data }) => {
      if (controller.signal.aborted) return;
      if (data.user_id !== source.user_id || data.instance_id !== source.instance_id || (data.runtime ?? 'hermes') !== runtime) {
        setFailed(true);
        return;
      }
      setSessions((current) => request.after ? [...current, ...data.sessions] : data.sessions);
      setNext(data.next);
    }).catch(() => {
      if (!controller.signal.aborted) setFailed(true);
    }).finally(() => {
      if (!controller.signal.aborted) setLoading(false);
    });
    return () => controller.abort();
  }, [request, runtime, source.user_id, source.instance_id, byInstance]);

  function load(after: string) {
    setLoading(true);
    setFailed(false);
    setRequest({ after });
  }

  const overLimit = !!next || sessions.length > trialSessionLimit;
  const allSelected = selected.length === sessions.length && sessions.every(({ id }) => selected.includes(id));

  return <section className="space-y-2 rounded-[var(--cm-radius-panel)] border border-[var(--cm-border-subtle)] p-3" aria-labelledby={headingId}>
    <h4 id={headingId} className="font-medium">
      {interpolate(copy.heading, { runtime: trialHistoryLabel[runtime] })} · #{source.instance_id}
    </h4>
    {loading && <p role="status">{copy.loading}</p>}
    {failed && <div className="flex flex-wrap items-center gap-2">
      <p role="alert">{copy.failed}</p>
      <button type="button" className={button} disabled={disabled || loading} onClick={() => load(request.after)}>
        {copy.retry}
      </button>
    </div>}
    {!loading && !failed && sessions.length === 0 && <p>{copy.empty}</p>}
    {sessions.length > 0 && <>
      <div className="flex flex-wrap items-center gap-2">
        <Button type="button" appearance="secondary" className="max-md:!min-h-11"
          disabled={disabled || loading || failed || overLimit}
          aria-describedby={overLimit ? `${headingId}-limit` : undefined}
          onClick={() => onChange(allSelected ? [] : sessions.map(({ id }) => id))}>
          {allSelected ? copy.clear : copy.selectAll}
        </Button>
        <span role="status">{interpolate(copy.count, { count: selected.length })}</span>
      </div>
      {overLimit && <p id={`${headingId}-limit`}>{interpolate(copy.overLimit, { limit: trialSessionLimit })}</p>}
      {runtime !== 'openclaw' && <p>{copy.related}</p>}
      <div className="max-h-52 space-y-1 overflow-y-auto">
        {sessions.map((session) => {
          const checked = selected.includes(session.id);
          const fullName = session.title ? `${session.title} · ${session.id}` : session.id;
          return <Tooltip key={session.id} relationship="inaccessible"
            content={{ children: fullName, className: '[overflow-wrap:anywhere]' }}>
            <label className="flex min-h-8 items-center gap-2 px-1 max-md:min-h-11">
              <input type="checkbox" className="shrink-0" checked={checked}
                disabled={disabled || (!checked && selected.length >= trialSessionLimit)}
                onChange={() => onChange(checked ? selected.filter((id) => id !== session.id) : [...selected, session.id])} />
              {session.title && <span className="min-w-0 truncate font-medium">{session.title}</span>}
              <span className={session.title ? 'max-w-[40%] shrink-0 truncate text-xs text-[var(--cm-muted)]' : 'min-w-0 truncate'}>
                {session.id}
              </span>
            </label>
          </Tooltip>;
        })}
      </div>
      {next && !failed && <button type="button" className={button} disabled={disabled || loading} onClick={() => load(next)}>
        {copy.more}
      </button>}
    </>}
  </section>;
}
