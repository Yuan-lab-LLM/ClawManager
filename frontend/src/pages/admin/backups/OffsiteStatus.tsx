import { useI18n } from '../../../contexts/I18nContext';

export type OffsiteCopy = { status: 'pending' | 'verified' | 'failed' | 'expiring' | 'expired'; sha256?: string; version?: string };

const labels = {
  zh: { shortFailure: '异地复制失败', pending: '异地副本待校验', verified: '异地副本校验通过', failed: '异地复制失败，已保留本地文件，将自动重试' },
  en: { shortFailure: 'Offsite copy failed', pending: 'Offsite verification pending', verified: 'Offsite copy verified', failed: 'Offsite copy failed. Local files are protected. Retrying automatically.' },
  ja: { shortFailure: '遠隔コピーに失敗', pending: '遠隔コピーの検証待ち', verified: '遠隔コピーの検証完了', failed: '遠隔コピーに失敗しました。ローカルファイルを保持して自動的に再試行します。' },
  ko: { shortFailure: '원격 복사에 실패', pending: '원격 사본 확인 대기 중', verified: '원격 사본 확인 완료', failed: '원격 복사에 실패했습니다. 로컬 파일을 보호하고 자동으로 다시 시도합니다.' },
  de: { shortFailure: 'Externe Kopie fehlgeschlagen', pending: 'Externe Kopie noch ungeprüft', verified: 'Externe Kopie geprüft', failed: 'Externe Kopie fehlgeschlagen. Lokale Dateien bleiben geschützt. Automatischer Neuversuch folgt.' },
};

export default function OffsiteStatus({ copy, compact }: { copy: OffsiteCopy; compact?: boolean }) {
  const { locale } = useI18n();
  const text = labels[locale.split('-')[0] as keyof typeof labels] ?? labels.en;
  if (copy.status === 'expired') return <span>{locale.startsWith('zh') ? '异地副本已按策略清理' : 'Offsite copy expired'}</span>;
  if (copy.status === 'expiring') return <span>{locale.startsWith('zh') ? '异地清理待确认' : 'Offsite expiry pending'}</span>;
  const message = compact && copy.status === 'failed' ? text.shortFailure : text[copy.status];
  const color = copy.status === 'verified' ? 'text-[var(--cm-success)]'
    : copy.status === 'failed' ? 'text-[var(--cm-error)]' : undefined;
  return <span role="status" className={color}>{message || text.pending}</span>;
}
