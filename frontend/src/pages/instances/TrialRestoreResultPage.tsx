import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { ChevronLeft, ChevronRight } from 'lucide-react';
import ExpandableSearch from '../../components/ExpandableSearch';
import { Badge, Button } from '@fluentui/react-components';
import { useMutation, useQuery } from '@tanstack/react-query';
import { isAxiosError } from 'axios';
import { useSearchParams } from 'react-router-dom';
import { downloadRestoreReport, restoredStatusLabel } from './restoreReport';
import UserLayout from '../../components/UserLayout';
import { useI18n } from '../../contexts/I18nContext';
import { getIEIRuntimePresentation, ownerRuntimeLogos } from '../../lib/ieiRuntimeCatalog';
import { useAuthStore } from '../../stores/authStore';
import { instanceService } from '../../services/instanceService';
import { getTrialRuntimeResult, type TrialRestoredInstance } from '../../services/trialRuntimeResult';

const pendingStates = new Set(['creating', 'starting', 'restarting', 'stopping', 'deleting', 'resetting', 'upgrading', 'recovering', 'migrating']);

function RestoreInstanceCard({ instance, scope, userID, zh }: { instance: TrialRestoredInstance; scope: string; userID: number; zh: boolean }) {
  const { locale, t } = useI18n();
  const id = instance.instance_id;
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
  const starting = status.data?.availability === 'starting';
  const pending = starting || pendingStates.has(current ?? '');
  const ready = !status.isError && !pending && current === 'running' &&
    (status.data?.availability === 'available' || (status.data?.availability == null && status.data?.pod_status === 'Running'));
  const stateText = status.isError ? (zh ? '状态读取失败' : 'Status unavailable')
    : starting ? (zh ? '正在启动' : 'Starting')
      : ready ? (zh ? '实例已就绪' : 'Instance ready')
        : current === 'running' ? (zh ? '等待运行入口就绪' : 'Waiting for runtime access')
          : current ? restoredStatusLabel(locale, current) : t('common.loading');

  const name = instance.name || instance.runtime;
  const runtime = getIEIRuntimePresentation(instance.runtime);
  const type = runtime.name + ' · ' + (instance.mode === 'pro' ? 'Pro' : 'Lite');
  const logo = ownerRuntimeLogos[runtime.id];
  return <li className="app-panel flex min-w-0 flex-col gap-3 p-4">
    <div className="flex min-w-0 items-start gap-3">
      {logo && <img src={logo} alt="" width={32} height={32} className="mt-0.5 size-8 shrink-0 object-contain" />}
      <div className="min-w-0 flex-1 space-y-1">
        <h3 className="flex min-w-0 items-baseline gap-2 font-semibold text-[var(--cm-ink)]">
          <span className="truncate" title={name}>{name}</span>
          <span className="shrink-0 text-sm font-normal text-[var(--cm-muted)]">#{id}</span>
        </h3>
        <div className="flex items-center gap-x-2 text-sm text-[var(--cm-muted)]">
          <span className="truncate" title={type}>{type}</span>
          <span className="shrink-0" aria-live="polite"><Badge appearance="tint" color={ready ? 'success' : current === 'error' || status.isError ? 'danger' : 'informative'}>{stateText}</Badge></span>
        </div>
      </div>
    </div>
  </li>;
}

function useGridCapacity() {
  const grid = useRef<HTMLUListElement>(null);
  const [capacity, setCapacity] = useState(0);
  useLayoutEffect(() => {
    const element = grid.current;
    if (!element) return;
    function measure(list: HTMLUListElement) {
      // auto-fill keeps the empty columns measurable even on the last page.
      const style = getComputedStyle(list);
      const columns = style.gridTemplateColumns.split(' ').length;
      const gap = parseFloat(style.rowGap);
      const rowHeight = parseFloat(style.gridAutoRows);
      const rows = Math.max(1, Math.floor((list.clientHeight + gap) / (rowHeight + gap)));
      setCapacity(columns * rows);
    }
    measure(element);
    const observer = new ResizeObserver(() => measure(element));
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  return { grid, capacity };
}

function RestoreInstanceList({ instances, scope, userID, zh }: { instances: TrialRestoredInstance[]; scope: string; userID: number; zh: boolean }) {
  const { locale } = useI18n();
  const [params, setParams] = useSearchParams();
  const { grid, capacity } = useGridCapacity();
  const query = params.get('q') ?? '';
  const [search, setSearch] = useState(query);
  // Keep typing synchronous and avoid polling a different page for every keystroke.
  useEffect(() => {
    if (query === search) return;
    const timer = window.setTimeout(() => {
      const updated = new URLSearchParams(params);
      updated.delete('page');
      if (search) updated.set('q', search);
      else updated.delete('q');
      setParams(updated, { replace: true });
    }, 200);
    return () => window.clearTimeout(timer);
  }, [params, query, search, setParams]);

  const term = query.trim().toLowerCase();
  const filtered = useMemo(() => {
    if (!term) return instances;
    const id = term.replace(/^#/, '');
    return instances.filter(item => (item.name || item.runtime).toLowerCase().includes(term)
      || (id && String(item.instance_id).includes(id)));
  }, [instances, term]);
  const requested = Number(params.get('page'));
  const pageCount = capacity ? Math.ceil(filtered.length / capacity) : 0;
  const page = Number.isSafeInteger(requested) && requested > 0 ? Math.min(requested, pageCount || 1) : 1;
  const start = (page - 1) * capacity;
  function navigate(next: number) {
    const updated = new URLSearchParams(params);
    if (next === 1) updated.delete('page');
    else updated.set('page', String(next));
    setParams(updated, { replace: true });
  }
  return <section aria-labelledby="restored-instances-heading" className="flex min-h-0 flex-1 flex-col gap-3">
    <div className="flex shrink-0 flex-wrap items-center justify-between gap-2">
      <div className="flex items-center gap-2">
        <h2 id="restored-instances-heading" className="text-base font-semibold text-[var(--cm-ink)]">{zh ? '已恢复的实例' : 'Restored instances'}</h2>
        <span aria-live="polite" className="text-sm tabular-nums text-[var(--cm-muted)]">
          {term && filtered.length.toLocaleString(locale) + ' / '}{instances.length.toLocaleString(locale)}
        </span>
      </div>
      <ExpandableSearch value={search} onChange={setSearch}
        label={zh ? '搜索已恢复的实例' : 'Search restored instances'} placeholder={zh ? '实例名称或 ID' : 'Instance name or ID'} />
    </div>
    {!filtered.length && <p role="status" className="app-panel shrink-0 p-4 text-sm text-[var(--cm-muted)]">
      {zh ? '没有匹配的实例。' : 'No matching instances.'}
    </p>}
    <ul ref={grid} className="m-0 grid min-h-[5rem] min-w-0 flex-1 list-none auto-rows-[5rem] grid-cols-[repeat(auto-fill,minmax(min(100%,21rem),1fr))] content-start gap-3 p-0">
      {filtered.slice(start, start + capacity).map(instance => (
        <RestoreInstanceCard key={instance.instance_id} instance={instance} scope={scope} userID={userID} zh={zh} />
      ))}
    </ul>
    {(pageCount > 1 || (!capacity && filtered.length > 1)) && <form aria-label={zh ? '实例分页' : 'Instance pagination'} className="flex shrink-0 flex-wrap items-center justify-end gap-2 text-sm tabular-nums"
      onSubmit={event => {
        event.preventDefault();
        navigate(Number(new FormData(event.currentTarget).get('page')));
      }}>
      <Button type="button" className="max-md:!min-h-11 max-md:!min-w-11 max-md:!px-2" disabled={page === 1}
        aria-label={zh ? '上一页' : 'Previous'} onClick={() => navigate(page - 1)}>
        <ChevronLeft size={16} aria-hidden="true" /><span className="max-md:hidden">{zh ? '上一页' : 'Previous'}</span>
      </Button>
      <input key={page} className="app-input w-16 !px-1 text-center max-md:!min-h-11" aria-label={zh ? '页码' : 'Page number'}
        name="page" type="number" inputMode="numeric" required min={1} max={pageCount} defaultValue={page}
        onFocus={event => event.currentTarget.select()} />
      <span aria-live="polite"><span className="sr-only">{page}</span> / {pageCount}</span>
      <Button type="submit" className="!min-w-11 !px-2 max-md:!min-h-11">{zh ? '跳转' : 'Go'}</Button>
      <Button type="button" className="max-md:!min-h-11 max-md:!min-w-11 max-md:!px-2" disabled={page === pageCount}
        aria-label={zh ? '下一页' : 'Next'} onClick={() => navigate(page + 1)}>
        <span className="max-md:hidden">{zh ? '下一页' : 'Next'}</span><ChevronRight size={16} aria-hidden="true" />
      </Button>
    </form>}
  </section>;
}

export default function TrialRestoreResultPage() {
  const { locale, t } = useI18n();
  const zh = locale.startsWith('zh');
  const title = zh ? '恢复结果' : 'Restore results';
  const userID = useAuthStore((state) => state.user?.id);
  const result = useQuery({ queryKey: ['trial-runtime-result', userID], queryFn: ({ signal }) => getTrialRuntimeResult(signal), enabled: !!userID, retry: false });
  const data = result.data;
  const scope = data && (data.restore_run_id || data.backup_id);
  const report = useMutation({
    mutationFn: async () => {
      if (data) await downloadRestoreReport(data, locale);
    },
  });
  const teams = data?.teams?.length ? data.teams : data?.team ? [data.team] : [];
  const resources = [
    ...(data?.ai_gateway ? [zh ? 'AI 网关' : 'AI Gateway'] : []),
    ...(data?.skill_hub ? ['Skill Hub'] : []),
    ...(data?.resources ? (zh ? ['平台设置', '扫描报告', '出站例外'] : ['Platform settings', 'Scan reports', 'Egress exceptions']) : []),
  ];
  const hasResources = teams.length > 0 || resources.length > 0;

  return <UserLayout title={title} fillHeight scrollableMain>
    <section aria-label={title} className="flex h-full shrink-0 flex-col gap-4">
      {result.isPending && <p role="status">{t('common.loading')}</p>}
      {result.isError && <div role="alert" className="app-panel flex flex-wrap items-center gap-3 p-4">
        <p>{zh ? '无法读取恢复结果。' : 'Could not load the restore results.'}</p>
        <button type="button" className="app-button-secondary max-md:min-h-11" onClick={() => void result.refetch()}>{zh ? '重试' : 'Retry'}</button>
      </div>}
      {data?.restore_run_id && <Button className="shrink-0 self-start max-md:!min-h-11" disabled={report.isPending} onClick={() => report.mutate()}>
        {report.isPending ? (zh ? '正在生成报告…' : 'Preparing report…') : (zh ? '下载验收报告' : 'Download acceptance report')}
      </Button>}
      {report.isError && <p role="alert">{zh ? '报告生成失败，请重试。' : 'Could not generate the report. Try again.'}</p>}
      {hasResources && <section className="app-panel min-w-0 shrink-0 space-y-2 p-4" aria-labelledby="restored-resources-heading">
        <h2 id="restored-resources-heading" className="text-base font-semibold text-[var(--cm-ink)]">{zh ? '已恢复的资源' : 'Restored resources'}</h2>
        <ul className="m-0 flex min-w-0 list-none flex-wrap items-center gap-x-5 gap-y-1 p-0 text-sm">
          {teams.map((team) => <li key={team.team_id} className="min-w-0 max-w-full">
            <span className="block truncate" title={team.name}>{team.name}</span>
          </li>)}
          {resources.map(label => <li key={label}>{label}</li>)}
        </ul>
      </section>}
      {data && !hasResources && data.instances.length === 0 && <p className="app-panel p-4 text-sm text-[var(--cm-muted)]">
        {zh ? '当前账号没有可查看的恢复结果。' : 'There are no restore results available to this account.'}
      </p>}
      {userID && scope && data && data.instances.length > 0 &&
        <RestoreInstanceList key={userID + ':' + scope} instances={data.instances} scope={scope} userID={userID} zh={zh} />}
    </section>
  </UserLayout>;
}
