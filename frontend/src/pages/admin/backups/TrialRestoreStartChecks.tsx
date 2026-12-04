import { useState } from 'react';
import {
  Badge, Button, Dialog, DialogActions, DialogBody, DialogContent, DialogSurface, DialogTitle, DialogTrigger,
  Table, TableBody, TableCell, TableHeader, TableHeaderCell, TableRow,
} from '@fluentui/react-components';
import { trialHistoryLabel, type TrialHistoryRuntime } from './trialHistoryRuntime';

export type RestoreInstanceStart = {
  instance_id: number;
  name: string;
  runtime: TrialHistoryRuntime;
  mode: 'lite' | 'pro';
  checks: { code: string; status: 'attention' | 'verify' | 'ready' }[];
};

const messages: Record<string, [zh: string, en: string]> = {
  pool_missing: ['未找到标准 Lite 运行池。请核对目标命名空间并部署该类型的运行池。', 'Standard Lite pool not found. Check the target namespace and deploy the pool for this runtime.'],
  pool_stopped: ['Lite 运行池副本数为 0。请启用该运行池。', 'The Lite pool has zero replicas. Enable this pool.'],
  pool_not_ready: ['Lite 运行池暂无就绪部署。请核对池 Pod 并等待发布完成。', 'The Lite pool deployment is not ready. Check the pool pods and wait for the rollout.'],
  pool_available: ['Lite 运行池有可用副本。', 'The Lite pool has available replicas.'],
  pool_unverified: ['无法核对 Lite 运行池。请检查目标端读取权限及运行池名称。', 'Could not verify the Lite pool. Check target read permissions and the pool name.'],
  pool_scheduler_disabled: ['当前登记会关闭 Lite 调度。请在运行池就绪后启用目标端调度。', 'This registration leaves Lite scheduling disabled. Enable target scheduling when the pool is ready.'],
  pro_lite_image: ['Pro 实例记录指向 Lite 镜像。请核对源实例的 Pro 镜像登记并重新备份。', 'This Pro instance references a Lite image. Correct the source Pro image registration and create a new backup.'],
  pro_image_unverified: ['请确认归档镜像支持 Pro 桌面并兼容该会话库。', 'Verify that the archived image supports the Pro desktop and this session store.'],
  shared_workspace_unregistered: ['未登记目标共享工作区。请核对 Lite 工作区配置。', 'No target shared workspace is registered. Check the Lite workspace configuration.'],
  pro_workspace_unregistered: ['本次未登记专属恢复卷。请核对目标 Pro 工作区配置。', 'No dedicated restore volume is registered for this instance. Check the target Pro workspace configuration.'],
  workspace_missing: ['未找到已登记的工作区卷。请在目标端核对 PVC 名称。', 'The registered workspace volume was not found. Check the target PVC name.'],
  workspace_unbound: ['工作区卷未就绪。请确认目标 PVC 已绑定。', 'The workspace volume is not ready. Confirm that the target PVC is bound.'],
  workspace_class_mismatch: ['目标卷的 StorageClass 与登记不一致。请核对存储配置。', 'The target PVC storage class differs from its registration. Check the storage configuration.'],
  workspace_unverified: ['无法核对工作区卷。请检查目标端读取权限和 PVC 状态。', 'Could not verify the workspace volume. Check target read permissions and PVC status.'],
  workspace_bound: ['已登记的工作区卷已绑定。', 'The registered workspace volume is bound.'],
  models_missing: ['目标库没有启用的模型。请在目标运行入口配置恢复账号可用的聊天模型。', 'The target database has no enabled models. Configure a chat model for the restored account on the target.'],
  model_access_unverified: ['目标库有启用的模型。请核对恢复后的归属账号有权使用聊天模型。', 'The target database has enabled models. Confirm that the restored owner can use a chat model.'],
  models_unverified: ['无法核对目标模型目录。请在目标运行入口检查恢复账号的模型配置。', 'Could not verify the target model catalog. Check model configuration for the restored account on the target.'],
  openclaw_agents: ['备份含非默认 Agent 的会话。请核对目标 OpenClaw 已登记对应 Agent。', 'This backup contains sessions for a non-default agent. Verify its registration on the target OpenClaw instance.'],
};

const statusText = {
  attention: ['需处理', 'Action needed'],
  verify: ['待核对', 'Needs verification'],
  ready: ['已核对', 'Verified'],
} as const;
const statusColor = { attention: 'warning', verify: 'informative', ready: 'success' } as const;
const shortReason: Record<string, [string, string]> = {
  pro_lite_image: ['Pro 镜像指向 Lite', 'Pro uses a Lite image'],
  pool_missing: ['运行池缺失', 'Pool missing'],
  pool_stopped: ['运行池已停止', 'Pool stopped'],
  pool_not_ready: ['运行池未就绪', 'Pool not ready'],
  pool_scheduler_disabled: ['调度未启用', 'Scheduling disabled'],
  shared_workspace_unregistered: ['共享工作区未登记', 'Shared volume not registered'],
  workspace_missing: ['工作区卷不存在', 'Workspace volume missing'],
  workspace_unbound: ['工作区卷未绑定', 'Workspace volume unbound'],
  workspace_class_mismatch: ['存储类不匹配', 'Storage class mismatch'],
  models_missing: ['目标未启用模型', 'No enabled models'],
};
const pageSize = 8;

export default function TrialRestoreStartChecks({ instances, zh }: { instances: RestoreInstanceStart[]; zh: boolean }) {
  const [page, setPage] = useState(0);
  const language = zh ? 0 : 1;
  const title = zh ? '实例启动前置检查' : 'Instance startup checks';
  const pageCount = Math.ceil(instances.length / pageSize);
  const currentPage = Math.min(page, pageCount - 1);
  return <section aria-label={title} className="space-y-2 pt-3">
    <h3 className="font-semibold">{title}</h3>
    <div className="overflow-x-auto rounded-lg border border-[var(--cm-border-subtle)]">
      <Table aria-label={title} className="min-w-[316px] table-fixed">
        <TableHeader>
          <TableRow className="bg-[var(--cm-subtle)]">
            <TableHeaderCell className="h-11 w-[38%] sm:w-[46%]">{zh ? '实例' : 'Instance'}</TableHeaderCell>
            <TableHeaderCell className="h-11">{zh ? '检查结果' : 'Check result'}</TableHeaderCell>
            <TableHeaderCell className="h-11 w-20 sm:w-[88px]">{zh ? '操作' : 'Action'}</TableHeaderCell>
          </TableRow>
        </TableHeader>
        <TableBody>
          {instances.slice(currentPage * pageSize, (currentPage + 1) * pageSize).map((instance) => {
            const issue = instance.checks.find((check) => check.status === 'attention');
            const status = issue ? 'attention'
              : instance.checks.some((check) => check.status === 'verify') ? 'verify' : 'ready';
            const reason = issue && shortReason[issue.code]?.[language];
            const name = instance.name || trialHistoryLabel[instance.runtime];
            const instanceLabel = `${name} #${instance.instance_id}`;
            return <TableRow key={instance.instance_id} className="h-11">
              <TableCell>
                <span className="flex min-w-0 items-center gap-1.5">
                  <span className="truncate" title={instanceLabel}>{name}</span>
                  <span className="shrink-0 text-[var(--cm-muted)]">#{instance.instance_id}</span>
                </span>
              </TableCell>
              <TableCell>
                <span className="flex min-w-0 items-center gap-2">
                  <Badge appearance="tint" color={statusColor[status]} className="shrink-0">{statusText[status][language]}</Badge>
                  {reason && <span className="hidden truncate sm:inline" title={reason}>{reason}</span>}
                </span>
              </TableCell>
              <TableCell>
                <Dialog>
                  <DialogTrigger disableButtonEnhancement>
                    <Button appearance="subtle" size="small" className="max-md:!min-h-11"
                      aria-label={zh ? `查看 ${instanceLabel} 的启动检查` : `View startup checks for ${instanceLabel}`}>
                      {zh ? '详情' : 'Details'}
                    </Button>
                  </DialogTrigger>
                  <DialogSurface>
                    <DialogBody>
                      <DialogTitle>{`${trialHistoryLabel[instance.runtime]} #${instance.instance_id}`}</DialogTitle>
                      <DialogContent>
                        <p className="mb-3 break-words text-[var(--cm-muted)]">{name} · {instance.mode === 'pro' ? 'Pro' : 'Lite'}</p>
                        <ul className="space-y-2">
                          {instance.checks.map((check) => <li key={check.code} className="flex items-start gap-2">
                            <Badge appearance="tint" color={statusColor[check.status]} className="shrink-0">{statusText[check.status][language]}</Badge>
                            <span>{messages[check.code]?.[language] ?? (zh ? '请核对目标端运行配置。' : 'Check the target runtime configuration.')}</span>
                          </li>)}
                        </ul>
                      </DialogContent>
                      <DialogActions>
                        <DialogTrigger disableButtonEnhancement><Button>{zh ? '关闭' : 'Close'}</Button></DialogTrigger>
                      </DialogActions>
                    </DialogBody>
                  </DialogSurface>
                </Dialog>
              </TableCell>
            </TableRow>;
          })}
        </TableBody>
      </Table>
    </div>
    {pageCount > 1 && <div className="flex flex-wrap items-center justify-end gap-2">
      <span aria-live="polite">{currentPage + 1} / {pageCount}</span>
      <Button disabled={currentPage === 0} onClick={() => setPage(currentPage - 1)}>{zh ? '上一页' : 'Previous'}</Button>
      <Button disabled={currentPage + 1 === pageCount} onClick={() => setPage(currentPage + 1)}>{zh ? '下一页' : 'Next'}</Button>
    </div>}
  </section>;
}
