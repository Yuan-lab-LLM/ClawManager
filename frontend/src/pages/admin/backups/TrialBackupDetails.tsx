import { useI18n } from '../../../contexts/I18nContext';

import { groups, type LocalizedLabel } from './trialDetailGroups';

const headings = {
  backup: ['备份明细', 'Backup details', 'バックアップの詳細', '백업 세부 정보', 'Sicherungsdetails'],
  restore: ['恢复明细', 'Restore details', '復元の詳細', '복원 세부 정보', 'Wiederherstellungsdetails'],
  technical: ['技术明细', 'Technical details', '技術的な詳細', '기술 세부 정보', 'Technische Details'],
  empty: ['没有可汇总的业务条目。', 'No items to summarize.', '集計対象の項目はありません。', '요약할 항목이 없습니다.', 'Keine Einträge für die Zusammenfassung.'],
} satisfies Record<string, LocalizedLabel>;

const languages = { zh: 0, en: 1, ja: 2, ko: 3, de: 4 } as const;

export default function TrialBackupDetails({ counts, restored, summaryClassName }: {
  counts: Record<string, number>;
  restored: boolean;
  summaryClassName: string;
}) {
  const { locale } = useI18n();
  const language = languages[locale.split('-')[0] as keyof typeof languages] ?? languages.en;
  const numbers = new Intl.NumberFormat(locale);
  const disclosureClassName = `${summaryClassName} max-md:py-3`;
  const technicalCounts = Object.entries(counts);
  const visibleGroups = groups.map(({ title, items }) => ({
    title: title[language],
    items: items.filter(([table]) => counts[table] > 0),
  })).filter(({ items }) => items.length > 0);

  if (!technicalCounts.length) return null;

  return <details>
    <summary className={disclosureClassName}>{headings[restored ? 'restore' : 'backup'][language]}</summary>
    <div className="space-y-3 pt-2">
      {visibleGroups.length > 0 ? <div className="grid max-w-6xl gap-2 sm:grid-cols-2 xl:grid-cols-3">
        {visibleGroups.map(({ title, items }) => <div key={title}
          className="min-w-0 rounded-[var(--cm-radius-panel)] bg-[var(--cm-subtle)] px-3 py-2">
          <h4 className="mb-1 font-semibold text-[var(--cm-ink)]">{title}</h4>
          <dl className="space-y-1">
            {items.map(([table, label]) => <div key={table} className="flex items-baseline justify-between gap-2">
              <dt className="min-w-0 break-words">{label[language]}</dt>
              <dd className="shrink-0 font-semibold tabular-nums text-[var(--cm-ink)]">{numbers.format(counts[table])}</dd>
            </div>)}
          </dl>
        </div>)}
      </div> : <p className="text-[var(--cm-muted)]">{headings.empty[language]}</p>}
      <details>
        <summary className={disclosureClassName}>{headings.technical[language]}</summary>
        <dl className="flex flex-wrap gap-x-5 gap-y-1 py-2">{technicalCounts.map(([table, count]) =>
          <div className="flex min-w-0 gap-2" key={table}><dt className="break-all">{table}</dt>
            <dd className="shrink-0 tabular-nums">{numbers.format(count)}</dd></div>)}</dl>
      </details>
    </div>
  </details>;
}
