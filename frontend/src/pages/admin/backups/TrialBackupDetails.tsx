import { useI18n } from '../../../contexts/I18nContext';

type LocalizedLabel = readonly [zh: string, en: string, ja: string, ko: string, de: string];

const groups: ReadonlyArray<{ title: LocalizedLabel; items: ReadonlyArray<readonly [string, LocalizedLabel]> }> = [
  {
    title: ['账号与实例', 'Accounts and instances', 'アカウントとインスタンス', '계정 및 인스턴스', 'Konten und Instanzen'],
    items: [
      ['users', ['账号', 'Accounts', 'アカウント', '계정', 'Konten']],
      ['instances', ['实例', 'Instances', 'インスタンス', '인스턴스', 'Instanzen']],
      ['user_quotas', ['账号配额', 'Account quotas', 'アカウントの割り当て', '계정 할당량', 'Kontingente']],
    ],
  },
  {
    title: ['团队协作', 'Team collaboration', 'チームでの作業', '팀 협업', 'Zusammenarbeit im Team'],
    items: [
      ['teams', ['团队', 'Teams', 'チーム', '팀', 'Teams']],
      ['team_members', ['团队成员', 'Team members', 'メンバー', '팀 멤버', 'Teammitglieder']],
      ['team_tasks', ['团队任务', 'Team tasks', 'チームタスク', '팀 작업', 'Teamaufgaben']],
      ['team_events', ['团队活动记录', 'Team activity records', 'チームの活動履歴', '팀 활동 기록', 'Teamaktivitäten']],
      ['custom_team_templates', ['自定义团队模板', 'Custom team templates', 'カスタムチームテンプレート', '사용자 지정 팀 템플릿', 'Benutzerdefinierte Teamvorlagen']],
    ],
  },
  {
    title: ['AI 网关', 'AI Gateway', 'AI ゲートウェイ', 'AI 게이트웨이', 'AI-Gateway'],
    items: [
      ['llm_models', ['模型', 'Models', 'モデル', '모델', 'Modelle']],
      ['llm_model_user_grants', ['模型访问授权', 'Model access grants', 'モデルのアクセス権', '모델 접근 권한', 'Modellzugriffsrechte']],
      ['routing_classifier_settings', ['模型路由设置', 'Model routing settings', 'モデルのルーティング設定', '모델 라우팅 설정', 'Modellrouting-Einstellungen']],
    ],
  },
  {
    title: ['Skill Hub', 'Skill Hub', 'Skill Hub', 'Skill Hub', 'Skill Hub'],
    items: [
      ['skills', ['技能', 'Skills', 'スキル', '스킬', 'Skills']],
      ['skill_versions', ['技能版本', 'Skill versions', 'スキルのバージョン', '스킬 버전', 'Skill-Versionen']],
      ['skill_hub_tags', ['技能标签', 'Skill tags', 'スキルタグ', '스킬 태그', 'Skill-Tags']],
    ],
  },
  {
    title: ['平台配置', 'Platform settings', 'プラットフォーム設定', '플랫폼 설정', 'Plattformeinstellungen'],
    items: [
      ['system_image_settings', ['系统镜像配置', 'System image settings', 'システムイメージ設定', '시스템 이미지 설정', 'Systemimage-Einstellungen']],
      ['openclaw_config_bundles', ['OpenClaw 配置包', 'OpenClaw configuration bundles', 'OpenClaw 設定バンドル', 'OpenClaw 구성 번들', 'OpenClaw-Konfigurationspakete']],
      ['openclaw_config_resources', ['OpenClaw 配置资源', 'OpenClaw configuration resources', 'OpenClaw 設定リソース', 'OpenClaw 구성 리소스', 'OpenClaw-Konfigurationsressourcen']],
      ['enterprise_auth_settings', ['企业登录设置', 'Enterprise sign-in settings', '企業向けサインイン設定', '기업 로그인 설정', 'Anmeldeeinstellungen für Unternehmen']],
      ['northbound_admin_settings', ['北向接口设置', 'Northbound API settings', 'ノースバウンド API 設定', '노스바운드 API 설정', 'Northbound-API-Einstellungen']],
    ],
  },
  {
    title: ['安全与审计', 'Security and auditing', 'セキュリティと監査', '보안 및 감사', 'Sicherheit und Audit'],
    items: [
      ['audit_logs', ['审计记录', 'Audit records', '監査ログ', '감사 기록', 'Auditprotokolle']],
      ['egress_private_exceptions', ['出站访问例外', 'Outbound access exceptions', '送信アクセスの例外', '아웃바운드 접근 예외', 'Ausnahmen für ausgehenden Zugriff']],
      ['risk_rules', ['风险规则', 'Risk rules', 'リスクルール', '위험 규칙', 'Risikoregeln']],
      ['security_scan_jobs', ['安全扫描任务', 'Security scan jobs', 'セキュリティスキャンジョブ', '보안 스캔 작업', 'Sicherheitsprüfaufträge']],
      ['security_scan_reports', ['安全扫描报告', 'Security scan reports', 'セキュリティスキャンレポート', '보안 스캔 보고서', 'Berichte zu Sicherheitsprüfungen']],
    ],
  },
];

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
