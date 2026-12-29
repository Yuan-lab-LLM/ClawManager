import { useEffect, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Button, Link as ActionLink, MessageBar, MessageBarBody, MessageBarTitle } from '@fluentui/react-components';
import { Link } from 'react-router-dom';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';

type RestoreIssue = 'failed' | 'unknown' | 'reset_failed' | 'reset_unknown';
type Alerts = {
  pending?: boolean;
  archive_issues?: number;
  offsite_issues?: number;
  restore_issue?: RestoreIssue;
  failed: boolean;
  skipped: boolean;
  freshness?: 'never' | 'empty' | 'overdue';
  storage?: 'low' | 'unknown';
  used_pct?: number;
  warning_pct?: number;
};

const labels = {
  zh: {
    offsite: '异地副本未通过校验',
    pending: '最近一次备份状态待确认', archives: '有异常归档',
    restore: {
      title: '恢复提醒', retry: '重试', open: '查看恢复记录', details: '查看相关记录', error: '无法更新恢复提醒',
      failed: '最近一次恢复失败', unknown: '最近一次恢复状态待确认',
      reset_failed: '上次清空恢复数据失败', reset_unknown: '上次清空恢复数据的结果待确认',
    },
    title: '备份提醒', failed: '最近一次备份失败', skipped: '上次定时备份未执行',
    never: '尚无成功备份', empty: '没有保留的备份', overdue: '近 7 天没有成功备份',
    low: '备份存储已用', limit: '预警线', unknown: '无法获取备份存储用量',
    error: '无法更新备份提醒', open: '查看备份',
  },
  en: {
    offsite: 'Offsite copies need attention',
    pending: 'Last backup status unknown', archives: 'Archives need attention',
    restore: {
      title: 'Restore alerts', retry: 'Retry', open: 'View restores', details: 'View related records', error: 'Could not update restore alerts',
      failed: 'Last restore failed', unknown: 'Last restore status unknown',
      reset_failed: 'Last reset failed', reset_unknown: 'Last reset status unknown',
    },
    title: 'Backup alerts', failed: 'Last backup failed', skipped: 'Last scheduled backup skipped',
    never: 'No successful backups yet', empty: 'No backups remain', overdue: 'No successful backups in 7 days',
    low: 'Backup storage used', limit: 'threshold', unknown: 'Backup storage usage unavailable',
    error: 'Could not update backup alerts', open: 'View backups',
  },
  ja: {
    offsite: '遠隔コピーの確認が必要です',
    pending: '直近のバックアップの状態は不明', archives: 'アーカイブに問題あり',
    restore: {
      title: '復元通知', retry: '再試行', open: '復元履歴を表示', details: '関連履歴を表示', error: '復元通知を更新できません',
      failed: '直近の復元に失敗', unknown: '直近の復元の状態は不明',
      reset_failed: '前回の初期化に失敗', reset_unknown: '前回の初期化の状態は不明',
    },
    title: 'バックアップ通知', failed: '直近のバックアップに失敗', skipped: '前回の定期バックアップは未実行',
    never: '成功したバックアップなし', empty: '保存中のバックアップなし', overdue: '過去 7 日間に成功したバックアップなし',
    low: 'バックアップ使用率', limit: '警告しきい値', unknown: 'ストレージ使用率を取得できません',
    error: 'バックアップ通知を更新できません', open: 'バックアップを表示',
  },
  ko: {
    offsite: '원격 사본 확인 필요',
    pending: '최근 백업 상태 확인 필요', archives: '보관 파일 확인 필요',
    restore: {
      title: '복원 알림', retry: '다시 시도', open: '복원 기록 보기', details: '관련 기록 보기', error: '복원 알림을 업데이트할 수 없습니다',
      failed: '최근 복원 실패', unknown: '최근 복원 상태 확인 필요',
      reset_failed: '최근 초기화 실패', reset_unknown: '최근 초기화 상태 확인 필요',
    },
    title: '백업 알림', failed: '최근 백업 실패', skipped: '지난 예약 백업 미실행',
    never: '성공한 백업 없음', empty: '보관 중인 백업 없음', overdue: '최근 7일간 성공한 백업 없음',
    low: '백업 저장소 사용률', limit: '경고 기준', unknown: '저장소 사용량을 확인할 수 없습니다',
    error: '백업 알림을 업데이트할 수 없습니다', open: '백업 보기',
  },
  de: {
    offsite: 'Externe Kopien prüfen',
    pending: 'Status des letzten Backups unbekannt', archives: 'Archive prüfen',
    restore: {
      title: 'Wiederherstellungswarnungen', retry: 'Erneut versuchen', open: 'Wiederherstellungen anzeigen', details: 'Zugehörige Einträge anzeigen', error: 'Warnungen zur Wiederherstellung konnten nicht aktualisiert werden',
      failed: 'Letzte Wiederherstellung fehlgeschlagen', unknown: 'Status der letzten Wiederherstellung unbekannt',
      reset_failed: 'Letztes Zurücksetzen fehlgeschlagen', reset_unknown: 'Status des letzten Zurücksetzens unbekannt',
    },
    title: 'Backup-Warnungen', failed: 'Letztes Backup fehlgeschlagen', skipped: 'Letztes geplantes Backup übersprungen',
    never: 'Noch kein erfolgreiches Backup', empty: 'Keine Backups mehr vorhanden', overdue: 'Seit 7 Tagen kein erfolgreiches Backup',
    low: 'Speicherbelegung', limit: 'Warnschwelle', unknown: 'Speicherbelegung unbekannt',
    error: 'Backup-Warnungen konnten nicht aktualisiert werden', open: 'Backups anzeigen',
  },
};

function useAlertLabels() {
  const { locale } = useI18n();
  const lang = locale.split('-')[0];
  return labels[lang as keyof typeof labels] ?? labels.en;
}

function useTrialAlerts(key: string | number, enabled = true) {
  return useQuery({
    enabled,
    refetchIntervalInBackground: typeof key === 'string' && key.startsWith('notify/'),
    queryKey: ['backup-alerts', key],
    queryFn: async ({ signal }) => {
      const response = await api.get<Alerts>('/admin/system-backup/trial/alerts', {
        signal, timeout: 12_000, validateStatus: status => [200, 204, 404].includes(status),
      });
      return response.status === 200 ? response.data : null;
    },
    refetchInterval: 30_000,
    refetchOnWindowFocus: 'always',
    refetchOnReconnect: 'always',
    retry: false,
    gcTime: 0,
  });
}

export function BackupNotifications({ revision }: { revision: string }) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const labels = useAlertLabels();
  const [enabled, setEnabled] = useState(false);
  const [denied, setDenied] = useState(false);
  const previous = useRef('');
  const { data, isError } = useTrialAlerts('notify/' + revision, enabled);
  const message = [isError && labels.error, data?.failed && labels.failed, data?.skipped && labels.skipped,
    !!data?.offsite_issues && labels.offsite, !!data?.archive_issues && labels.archives,
    data?.storage === 'low' && labels.low + ' ' + data.used_pct + '%',
    data?.freshness === 'overdue' && labels.overdue, data?.freshness === 'empty' && labels.empty,
  ].filter(Boolean).join(' · ');

  useEffect(() => {
    if (!enabled || (!data && !isError) || previous.current === message) return;
    const timer = window.setTimeout(() => {
      try {
        const note = new Notification(labels.title, { tag: 'cm-backup', body: message || (zh ? '异常已解除' : 'Issues resolved') });
        note.onclick = () => { window.focus(); note.close(); };
        previous.current = message;
      } catch { setDenied(true); setEnabled(false); }
    }, 0);
    return () => window.clearTimeout(timer);
  }, [enabled, message, labels.title, zh, data, isError]);

  if (!window.isSecureContext || !('Notification' in window)) return null;
  return <div className="flex flex-wrap items-center gap-2 text-sm">
    <Button type="button" className="max-md:!min-h-11" aria-pressed={enabled} onClick={async () => {
      if (enabled) { setEnabled(false); previous.current = ''; return; }
      try {
        const granted = await Notification.requestPermission() === 'granted';
        setEnabled(granted);
        setDenied(!granted);
      } catch { setDenied(true); }
    }}>{enabled ? (zh ? '关闭桌面提醒' : 'Disable desktop alerts') : (zh ? '开启备份异常桌面提醒' : 'Enable desktop backup alerts')}</Button>
    {enabled && <span role="status">{zh ? '仅在当前备份页面打开时生效' : 'Active while this backup page stays open'}</span>}
    {denied && <span role="alert">{zh ? '无法发送桌面提醒，请检查浏览器通知权限。' : 'Desktop alerts unavailable. Check browser permissions.'}</span>}
  </div>;
}

export function RestoreAlert({ revision, onShow }: {
  revision: string;
  onShow: (outcome: 'unknown' | 'failed' | 'reset') => void;
}) {
  const text = useAlertLabels().restore;
  const { data, isError, isFetching, refetch } = useTrialAlerts(revision);
  const issue = data?.restore_issue;
  if (!issue && !isError) return null;
  const reset = issue === 'reset_failed' || issue === 'reset_unknown';
  return <MessageBar intent={issue === 'failed' || issue === 'reset_failed' ? 'error' : 'warning'} layout="multiline">
    <MessageBarBody>
      {issue && <>{text[issue]}{' '}
        <ActionLink as="button" className="max-md:!min-h-11"
          onClick={() => onShow(reset ? 'reset' : issue)}>{text.details}</ActionLink>{' '}</>}
      {isError && <>{text.error}{' '}
        <Button className="max-md:!min-h-11" disabledFocusable={isFetching} onClick={() => void refetch()}>
          {text.retry}
        </Button></>}
    </MessageBarBody>
  </MessageBar>;
}

export default function BackupAlerts({ userID }: { userID: number }) {
  const text = useAlertLabels();
  const { data, isError } = useTrialAlerts(userID);
  const issue = data?.restore_issue;
  const heading = issue ? text.restore : text;
  const messages = [
    isError && heading.error,
    issue && text.restore[issue],
    data?.pending && text.pending,
    !!data?.offsite_issues && text.offsite + ' (' + data.offsite_issues + ')',
    !!data?.archive_issues && text.archives,
    data?.failed && text.failed,
    data?.skipped && text.skipped,
    data?.freshness && text[data.freshness],
    data?.storage === 'unknown' && text.unknown,
    data?.storage === 'low' && text.low + ' ' + data.used_pct + '% (' + text.limit + ' ' + data.warning_pct + '%)',
  ].filter(Boolean);
  if (!messages.length) return null;

  return <div className="mb-3 min-w-0 shrink-0">
    <MessageBar intent={data?.failed || issue === 'failed' || issue === 'reset_failed' ? 'error' : 'warning'} layout="multiline">
      <MessageBarBody>
        <MessageBarTitle>{heading.title}</MessageBarTitle>
        {messages.join(' · ')}{' '}
        <Link to="/admin/backups/records" className="inline-flex items-center text-[var(--cm-primary)] underline focus-visible:outline-2 focus-visible:outline-[var(--cm-focus)] max-md:min-h-11">{heading.open}</Link>
      </MessageBarBody>
    </MessageBar>
  </div>;
}
