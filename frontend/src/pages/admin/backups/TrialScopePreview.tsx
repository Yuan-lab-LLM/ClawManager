import TrialBackupDetails from './TrialBackupDetails';
import { useI18n } from '../../../contexts/I18nContext';

type Group = 'users' | 'instances' | 'teams';
export type Preview = {
  counts?: Record<string, number>;
  totals?: Partial<Record<Group, number>>;
  linked?: Partial<Record<Group, number>>;
  excluded_pro?: number;
  linked_ids?: Partial<Record<Group, number[]>>;
  missing_teams?: number[];
  excluded_pro_ids?: number[];
  lite_site?: boolean;
  blocker?: string;
};

const labels = {
  zh: ['预览范围', '正在核对范围…', '账号', '实例', '团队', '本次包含 / 总数', '自动关联', '未包含', '整站包不含 Pro 实例', '范围检查失败，请重试'],
  en: ['Preview scope', 'Checking scope…', 'Accounts', 'Instances', 'Teams', 'Included / Total', 'Auto-included', 'Excluded', 'Pro instances excluded from site backup', 'Scope check failed. Try again.'],
  ja: ['範囲を確認', '確認中…', 'アカウント', 'インスタンス', 'チーム', '対象 / 合計', '自動追加', '対象外', 'サイト対象外の Pro インスタンス', '確認できません。再試行してください。'],
  ko: ['범위 확인', '확인 중…', '계정', '인스턴스', '팀', '포함 / 전체', '자동 포함', '제외', '사이트에서 제외된 Pro 인스턴스', '확인 실패. 다시 시도하세요.'],
  de: ['Vorschau', 'Prüfung läuft…', 'Konten', 'Instanzen', 'Teams', 'Enthalten / Gesamt', 'Automatisch', 'Ausgeschlossen', 'Ausgeschlossene Pro-Instanzen', 'Prüfung fehlgeschlagen. Erneut versuchen.'],
};

function usePreviewLabels() {
  const { locale } = useI18n();
  return labels[locale as keyof typeof labels] ?? labels.en;
}

export function PreviewLabel({ pending }: { pending: boolean }) {
  const words = usePreviewLabels();
  return <>{words[pending ? 1 : 0]}</>;
}

export default function TrialScopePreview({ preview, reason }: { preview: Preview; reason: (code: string) => string }) {
  const words = usePreviewLabels();
  const examples = (ids?: number[], count?: number) => ids?.length
    ? ' · ' + ids.map(id => '#' + id).join(', ') + (count && count > ids.length ? ' …' : '') : '';
  if (preview.blocker) return <p role="alert" className="text-[var(--cm-error)]">
    {preview.blocker === 'request' ? words[9] : reason(preview.blocker)}{examples(preview.missing_teams)}
  </p>;
  return <div role="status" className="space-y-2">
    <div className="overflow-x-auto">
      <table aria-label={words[0]} className="w-full text-left [&_th]:font-semibold [&_td]:px-2 [&_th]:px-2 [&_tr]:h-11 [&_tr]:whitespace-nowrap [&_tr]:border-b [&_tr]:border-[var(--cm-border-subtle)]">
        <thead><tr><th scope="col"><span className="sr-only">{words[0]}</span></th><th>{words[5]}</th><th>{words[6]}</th><th>{words[7]}</th></tr></thead>
        <tbody>{(['users', 'instances', 'teams'] as const).map((key, index) => {
          const count = preview.counts?.[key] ?? 0;
          const total = preview.totals?.[key];
          return <tr key={key}><th scope="row">{words[index + 2]}</th><td>{count} / {total ?? '—'}</td>
            <td>{preview.linked?.[key] ?? '—'}</td><td>{total === undefined || total < count ? '—' : total - count}</td></tr>;
        })}</tbody>
      </table>
    </div>
    {(['users', 'instances'] as const).map((key, index) => preview.linked_ids?.[key]?.length
      ? <p key={key}>{words[6]} · {words[index + 2]}{examples(preview.linked_ids[key], preview.linked?.[key])}</p> : null)}
    {preview.counts && <TrialBackupDetails counts={preview.counts} restored={false} summaryClassName="cursor-pointer py-2 font-semibold" />}
    {preview.lite_site && <p>{words[8]} · {preview.excluded_pro ?? (preview.totals ? 0 : '—')}{examples(preview.excluded_pro_ids, preview.excluded_pro)}</p>}
  </div>;
}
