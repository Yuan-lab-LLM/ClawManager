# ClawManager 备份试行版使用手册

## 开始前

源端和目标端均从管理员导航进入 **备份**（`/admin/backups/records`）。演练使用两个独立的 Kubernetes namespace。若源和目标位于不同集群，页面交付步骤相同。

源端保存要备份的账号、实例和团队内容。目标端需要一个可登录的管理入口和一个已准备的空恢复业务库。恢复完成后，可在目标运行入口用恢复的账号登录，启动实例和团队。

环境已准备时，从[源端页面操作](#prepare-source-backup)开始。创建备份时可用默认的 **全部可备份内容**，也可切换到 **自选备份内容**。下载交付包并在[目标管理入口导入](#import-backup-package)，最后用恢复后的账号完成[实例验收](#restore-acceptance)。

### 平台前置配置

**「查看源和目标配置」是只读面板。** 面板中的「集群」和「命名空间」来自平台预先登记的源、目标配置。同一集群演练可填写相同的集群标识，并分别填写源和目标的 namespace。跨集群演练填写各端对应的集群标识和 namespace。

| 位置 | 平台准备内容 |
| --- | --- |
| 两端 | 固定 CM 镜像摘要、Kubernetes 服务账号、准备任务、归档 PVC 和试行密钥 Secret 引用。升级应用时，同时核对该镜像要求的观测日志持久卷和独立观测加密密钥。 |
| 源端 | 现有业务库和专用只读账号、可写归档卷及独立读回挂载。需要采集会话或工作区文件时，登记允许采集的实例和目录。 |
| 目标端 | 可登录的管理入口、独立的空恢复业务库、恢复写账号、独立复核只读账号、与源包匹配的解密密钥，以及所需工作区卷。启用页面上传时，配置专用导入接收器，恢复服务从只读挂载读取原件。 |

下文先说明如何在现有 namespace 完成源端备份，然后说明如何把交付包恢复到目标端。密钥通过独立渠道交付，交接单和交付包携带恢复所需的产物及校验信息。

## 1. 更新现有 namespace 的 ClawManager 镜像

使用可从集群拉取的试行版内网镜像，完整填写 `仓库/镜像@sha256:摘要`。升级前核对业务库迁移权限、`CLAWMANAGER_OBSERVABILITY_DIR` 对应的持久卷，以及 `CLAWMANAGER_OBSERVABILITY_KEY`。观测日志和备份使用各自的密钥。

由 Helm 或 GitOps 管理的环境走原发布流程。直接管理 Deployment 时，可用 Windows PowerShell 执行以下命令。先把前五个变量替换为现场值，后续命令继续使用这些变量。

```powershell
$trialContext = '<源集群的 kubectl context>'
$trialNs = '<现有的源 namespace>'
$trialDeploy = '<ClawManager Deployment 名>'
$trialContainer = '<ClawManager 容器名>'
$trialImage = '<内网镜像仓库/镜像@sha256:摘要>'

kubectl --context $trialContext -n $trialNs set image "deployment/$trialDeploy" "$trialContainer=$trialImage"
kubectl --context $trialContext -n $trialNs rollout status "deployment/$trialDeploy"
```

滚动更新成功后，确认源端页面能正常登录，原有用户和实例能正常查看。

## 2. 首次登记备份环境

平台管理员在试行版代码仓库的根目录执行本节命令。脚本需要 Python 3。Windows 提供 `py` 启动器时按示例执行，只有 `python` 命令时，将 `py -3 -B` 换为 `python -B`。

### 2.1 读取现有部署和迁移目录摘要，填写登记文件

复制[登记配置模板](../deployments/k8s/system-backup-trial-registration.example.json)。先查看现有 Deployment 的服务账号、容器名和镜像，再从已经更新的容器读取迁移目录摘要。

```powershell
$trialConfig = '.\trial-registration.json'
$trialScript = '.\scripts\system-backup-trial-register.py'

kubectl --context $trialContext -n $trialNs get deployment $trialDeploy `
  -o 'custom-columns=SA:.spec.template.spec.serviceAccountName,CONTAINERS:.spec.template.spec.containers[*].name,IMAGES:.spec.template.spec.containers[*].image'

kubectl --context $trialContext -n $trialNs exec "deployment/$trialDeploy" -c $trialContainer -- `
  /usr/local/bin/system-backup-migrate -catalog-only

if (-not (Test-Path -LiteralPath $trialConfig)) {
    Copy-Item .\deployments\k8s\system-backup-trial-registration.example.json $trialConfig
}
```

打开 `trial-registration.json`，按实际环境填写。源、目标分别在各自的 MySQL 执行 `SELECT @@server_uuid;` 获取服务器 UUID。

| 字段 | 填写内容 |
| --- | --- |
| `migration_catalog_sha256` | `-catalog-only` 命令输出的同名字段。 |
| `source.cluster`、`source.namespace` | 当前集群标识和现有的源 namespace。 |
| `source.image`、`source.service_account` | CM 容器的完整 digest 镜像引用和现有 CM Pod 的服务账号。 |
| `source.artifact_claim`、`source.artifact_storage_class` | 源端专用归档 PVC 名和实际 StorageClass。 |
| `source.key_secret`、`source.source_read_secret` | 准备 Job 将写入的备份密钥和备份专用只读账号所用的两个独立 Secret 名。 |
| `source.prepare` | 实际业务库名、MySQL UUID、MySQL 账号允许的连接来源 `account_host`、准备 Job 名和版本、Job 专用服务账号、环境 ConfigMap 名、DSN Secret、CA ConfigMap，以及卷权限所用的 UID 和 GID。 |
| `target`、`target_isolation_confirmed` | 按模板填预先选定的隔离目标，核实隔离后将 `target_isolation_confirmed` 设为 `true`。同一集群使用相同的集群标识和不同的 namespace。目标 namespace 以 `cm-drill-` 开头，恢复业务库以 `cm_drill_trial_` 开头，目标使用独立的 MySQL 实例，`server_uuid` 与源端不同。 |

只做备份时仍需填好 `target`。本节命令只部署源端的准备任务和应用配置。

### 2.2 准备源端归档卷和数据库连接

在源 namespace 创建或选定专用归档 PVC，配置实际的 StorageClass 和容量。CM Pod 和准备 Job 都会挂载该卷，存储配置需支持两者访问。确认准备 Job 和 CM 的运行身份能够写入归档，并通过只读挂载独立读回。

准备 Job 使用专用的数据库管理凭据，用于创建备份专用的只读账号并授予指定业务表的 `SELECT` 权限。用受保护的文件向 Secret 提供 DSN，连接远程 MySQL 时使用 `用户:密码@tcp(MySQL地址:3306)/业务库名?tls=true` 形式。CA 文件使用 PEM 格式的信任链。

```powershell
$trial = Get-Content -Raw -LiteralPath $trialConfig | ConvertFrom-Json
$trialJob = $trial.source.prepare.job_name
$trialDsnFile = '<受保护的 DSN 文件路径>'
$trialCaFile = '<CA bundle PEM 文件路径>'

kubectl --context $trialContext -n $trialNs get pvc $trial.source.artifact_claim

# 首次创建时执行，已有资源可核对并复用
kubectl --context $trialContext -n $trialNs create secret generic `
  $trial.source.prepare.owner_dsn_secret "--from-file=dsn=$trialDsnFile"

kubectl --context $trialContext -n $trialNs create configmap `
  $trial.source.prepare.ca_configmap "--from-file=ca-bundle.crt=$trialCaFile"
```

需要备份会话或工作区文件时，在 `source` 中登记专用的 `workspace_claim`，以及对应的 `hermes_history`、`native_history` 或 `workspace_files`。源端以只读方式挂载该工作区卷，并按登记的实例和目录提供内容选择。字段约束见[登记脚本](../scripts/system-backup-trial-register.py)。

逐个登记实例内容时，每份交付包最多登记 16 个实例的会话和工作区。在顶层 `instance_contents` 中为每个实例填写 `source_workspace_claim`、`target_workspace_claim`，以及一项 `hermes_history` 或 `native_history`。需要备份文件的实例再填写 `workspace_files`。Lite 实例使用目标端登记的共享工作区，Pro 实例分别使用专用目标卷。为每个 Hermes 实例按登记的 UID 准备目标 `home/.hermes` 空目录。源端和目标端各用登记脚本的 `instance-content-scripts` 命令生成并创建适配器 ConfigMap，再应用各自的 `app-patch`。

OpenCode Lite、OpenClaw Lite 和 DeepSeek Harness Lite 使用 `source.native_history`。填写 `runtime` 为 `opencode`、`openclaw` 或 `deepseek-harness`，并登记 `user_id`、`instance_id`、实例在卷上的 `run_as_user`、固定摘要的 `image` 和专用 `script_configmap`。`source_project_root` 和 `target_project_root` 分别填写源、目标 Runtime 看到的项目根绝对路径。需要连同工作区文件备份时，同时为这个实例登记 `source.workspace_files`。DeepSeek Harness 会话采集使用原生 0.2.1-rc.3 模块，同时备份恢复所需的关联会话和会话中引用的上传附件。

登记 `run_as_user` 前，用 `stat -c %u` 读取源快照中同一实例 `home` 的数字 UID，再用该 UID 准备目标 `home`。运行池使用实例的实际 UID 访问恢复的原生会话库和工作区。

源端卷需包含已停写或一致性快照中的 `opencode/user-<user_id>/instance-<instance_id>/home/.local/share/opencode/opencode.db`。目标 `workspace_claim` 需由恢复后的 Runtime 使用，并提前创建同一实例的 `home`，由对应实例 UID 持有，运行组可访问。目标适配器先导入临时库，再以原子方式发布到该 `home` 下。已有会话库仅在独立读回与备份一致时允许重试。两端容器镜像需包含 Python 3 和 `/usr/local/bin/opencode` v2.0.27，目标卷需支持原子无覆盖重命名。

OpenClaw 的源端卷使用同样的快照约定。其会话保存在 `openclaw/user-<user_id>/instance-<instance_id>/home/.openclaw/agents/`，可采集 JSONL、SQLite 和 SQLite 冷归档。两端镜像需包含 Python 3、Node 24.16 至 24.x 或 26.1 及以上，以及 `/usr/local/lib/node_modules/openclaw/openclaw.mjs` 2026.10.2。恢复会在临时目录运行 OpenClaw 原生迁移，通过逐条读回后，再发布到目标 `home` 下对应 Agent 的 `agent/openclaw-agent.sqlite`。先按实例 UID 准备目标 `home`，并使用支持原子无覆盖重命名的卷。已有会话库或旧版会话发生冲突时，恢复会报错。

DeepSeek Harness 的源端快照需包含 `deepseek-harness/user-<user_id>/instance-<instance_id>/home/.dsh` 的 `sessions` 和 `attachments`。在目标卷按实例 UID 准备对应的 `home`，并使用支持原子无覆盖重命名和硬链接的文件系统。恢复先在临时目录用原生模块写入并读回，再发布附件和会话。补跑时校验已有数据，发现同一会话或附件内容不同时报告冲突。

### 2.3 创建准备 Job 和环境 ConfigMap

```powershell
# 首次创建备份密钥和只读账号的空 Secret，由准备 Job 填充
py -3 -B $trialScript --config $trialConfig --side source placeholders |
  kubectl --context $trialContext -n $trialNs create -f -

# 创建挂起的准备 Job、Job 专用服务账号和权限
py -3 -B $trialScript --config $trialConfig --side source render |
  kubectl --context $trialContext -n $trialNs apply -f -

# 使用已创建的 Job 生成环境 ConfigMap，绑定实际 Job UID
kubectl --context $trialContext -n $trialNs get job $trialJob -o json |
  py -3 -B $trialScript --config $trialConfig --side source profile --job - |
  kubectl --context $trialContext -n $trialNs apply -f -
```

Job 此时保持挂起，后面由管理员在页面启动。内网镜像仓库需要认证时，给准备 Job 的服务账号配置相应的镜像拉取凭据。已填充的备份密钥和只读账号 Secret 要保留。 [准备 Job 模板](../deployments/k8s/system-backup-trial-prepare.yaml.template)

登记了 `hermes_history` 时，应用脚本生成的采集脚本 ConfigMap。

```powershell
py -3 -B $trialScript --config $trialConfig --side source hermes-source-script |
  kubectl --context $trialContext -n $trialNs apply -f -
```

登记了 `native_history` 时，用 `native-history-script` 生成源端 ConfigMap。

```powershell
py -3 -B $trialScript --config $trialConfig --side source native-history-script |
  kubectl --context $trialContext -n $trialNs apply -f -
```

### 2.4 给源端 ClawManager 部署挂载试行配置

从实际 Deployment 生成 `app-patch`。直接管理 Deployment 时应用 JSON 补丁。由 Helm 或 GitOps 管理时，把补丁描述的挂载、环境变量和采集容器配置合入原发布配置，再走原发布流程。

```powershell
$trialPatchFile = '.\trial-source-app-patch.json'

$trialPatch = kubectl --context $trialContext -n $trialNs get deployment $trialDeploy -o json |
  py -3 -B $trialScript --config $trialConfig --side source app-patch `
    --deployment - --container $trialContainer

if ($LASTEXITCODE -ne 0 -or -not $trialPatch) {
    throw '生成源端 Deployment 补丁失败'
}
$trialPatch | Set-Content -LiteralPath $trialPatchFile -Encoding ascii

# 以下两条用于直接管理 Deployment 的环境
kubectl --context $trialContext -n $trialNs patch deployment $trialDeploy `
  --type=json --patch-file $trialPatchFile

kubectl --context $trialContext -n $trialNs rollout status "deployment/$trialDeploy"
```

补丁绑定生成时的 Deployment 版本。如果应用时提示版本已变动，重新读取 Deployment 生成补丁。滚动更新成功后，用管理员账号到源端页面启动准备任务。

<a id="prepare-source-backup"></a>
## 3. 在源端页面检查并准备

用管理员账号打开源端 **备份**（`/admin/backups/records`），点 **检查环境就绪状态**，展开 **查看源和目标配置**，核对源 namespace、目标 namespace 和归档卷。首次看到 **准备备份环境** 时，点击它，等任务完成后再次检查。源库只读权限、备份密钥、归档写入和独立读回都通过后，就可以备份。

如需留档或定位缺项，打开 **下载** 菜单，选择 **环境检查报告**。

## 4. 创建并下载备份

- 点 **创建备份**。默认选中 **全部可备份内容**，提交后生成一个交付包。需要缩小范围时，切到 **自选备份内容**。
- **备份多实例会话和工作区文件**，点 **创建备份** 并选择备份范围。在 **自选备份内容** 中，可分别点 **全选账号** 和 **全选实例**，再取消个别勾选。选中的范围须包含一个启用的管理员。勾选实例会自动包含其归属账号和配额。
- 选好范围后，在 **实例会话和工作区** 中点 **全选范围内已登记的内容**，再点 **创建备份**。也可展开实例，分别选择会话和目录。目录范围含子目录。每个实例最多手动选择 64 场会话，系统会保留恢复所需的父会话。
- **备份团队**，点 **创建备份** 并选择备份范围。可单独勾选团队，也可将团队和所选账号、实例装进一个包，一次导入和恢复。选择全部时会自动包含已登记的团队。 [Teams 专项备份](#teams-backup)
- **备份 AI 网关**，点 **创建备份** 并选择备份范围，可单独勾选 **AI 网关**，也可同时选择账号、实例和已登记的团队。选择 **全部可备份内容** 会自动包含已登记的 AI 网关。 [AI 网关专项备份](#ai-gateway-backup)
- **备份 Skill Hub**，在 **创建备份** 的范围中勾选 **Skill Hub**，可与其他已登记范围一起导出。选择 **全部可备份内容** 会自动包含 Skill Hub。 [Skill Hub 专项备份](#skill-hub-backup)
- **备份平台资源管理**，在 **创建备份** 的范围中勾选 **平台资源管理**，也可与其他范围同包。选择 **全部可备份内容** 会自动包含已登记的专项。 [平台资源管理专项备份](#platform-resources-backup)
- 点 **预览范围**，按账号、实例和团队核对本次包含数、源端总数、自动关联数及未包含数。整站包会单列排除的 Pro 实例。自动关联的账号与实例、排除的 Pro 实例和未登记的团队各最多列出 10 个编号。展开 **备份明细** 查看专项记录计数。总数来自额外的只读查询，无法获取时显示“—”。预览不生成归档，不验证安装包或工作区文件内容。修改选择后重新预览，创建时系统会再次检查。
- 等任务显示 **独立读回校验通过**，点 **下载备份交付包**。保存原始 `.tar`，记录备份 ID、密文 SHA-256 和内容计数，并通过独立渠道保管对应的解密密钥。`.tar` 内已经包含 `.trial` 密文、`.receipt` 回执和交接单。

单独登记实例内容时，Hermes、OpenClaw、OpenCode 和 DeepSeek Harness 的 Lite、Pro 可放在同一份交付包内，此流程最多登记 16 个实例。下载前按实例核对会话数、消息数和工作区条目数。

### 任务进度与历史记录

在 **备份与恢复记录** 中按时间倒序翻页，展开任务查看操作人、任务编号、阶段、耗时、内容计数和可用的密文摘要。Lite 整站任务会按已处理的工作区公布进度，打包时显示已处理条目和字节数。工作区写入后仍需读回校验，以最终任务状态为准。

**文件存在** 表示归档回执与文件大小通过初步检查。点 **校验归档** 会重新读取密文并核对摘要，整站包也会检查独立工作区密文，耗时与归档大小有关。可在源端点 **重新下载**，交付包使用当前登记的目标。归档不可用时先检查挂载和原始文件。重启后未能确认结束状态的任务显示 **状态待确认**，请先核实原任务和归档。历史记录不能用于跳过恢复预检或启用隔离运行。

已结束的任务可点 **编辑名称和备注**，名称最多 80 个字符，备注最多 500 个字符。其他管理员也可以查看，请勿填写密钥或凭据。确认已有独立副本后，可在源端点 **删除归档**。确认后系统核验密文并永久移除源端对应文件，保留任务记录和已导入的副本。若中途失败，检查归档卷后点 **继续删除**。

失败的备份可点 **按原范围重新备份**。系统加密保存失败任务的选择参数，重试时重新检查环境和可用范围，读取当前源数据并生成新任务。登记或密钥变更后请重新选择。失败的恢复如果已有明确的备份 ID 和摘要，可点 **重新检查并准备恢复**。核对预检结果后手动执行，不会自动清空数据。

点 **检查此备份**，对照 CM 镜像、工作区存储类和备份包含的业务表数量。旧包未记录的字段及无法读取的目标数量显示为“未知”。相同数量不保证内容一致。已启用过的目标即使切回管理页也会保留业务保护，此时可导入和预检，不能直接覆盖原站。

更新包含迁移 126 的 CM 后重新核对迁移目录摘要和两端登记。历史记录从本版开始写入本端管理库，按源或目标、集群、命名空间及归档卷区分。之前的交付包保留原来的导入路径。

<a id="lite-site-backup"></a>
### 整站单包备份

登记整站备份后，在源端点 **创建备份** 并选择 **全部可备份内容**。一次生成一个加密交付包，包含全部账号和配额、所有受支持的 Lite 实例及其会话和工作区、站内团队及其成员、历史和共享文件，以及已登记的 AI Gateway、Skill Hub、平台资源、OpenClaw 配置、自定义团队模板和站点策略。Pro 实例及其独立 PVC 超出整站备份范围。仍有未登记的站内团队时，整站备份会报错并等待补齐登记。

1. 停止源端 Lite 实例和团队，等待写操作完成，为同一恢复点准备数据库基线和独立只读快照 PVC。通过 `source.workspace_claim` 和 `source.lite_site_snapshot_uid` 登记该卷。快照要同时保留所有 Lite 实例的 `<运行时>/user-<用户 ID>/instance-<实例 ID>` 和团队共享目录的 `teams/user-<用户 ID>/team-<团队 ID>-shared`。逐个登记团队的停止证明和共享卷来源，每项 `snapshot_claim_uid` 均填写同一个快照 PVC 的 UID。源准备任务会授予核对停写和团队归属所需的只读权限。
2. 为目标登记空恢复库、独立共享工作区和隔离运行入口。共享工作区和 Lite 运行池使用同一个卷。应用登记工具生成的准备 Job、权限和两端挂载。运行池尚未接入时，可以先启用入口供用户登录验收。
3. 等源端显示 **独立读回校验通过**，下载一个 `.tar`。目标导入整个文件，点击 **检查此备份**，然后执行恢复。数据库独立对账后，恢复端逐实例处理工作区、写入并独立读回校验。重试只复用和包内容完全一致的既有实例目录。应用镜像内的代理会流式传输试用交付包，文件上限由应用的试用配置控制。如果入口前还有 Ingress 或其他代理，也要为交付包的导入、下载和直传路径配置足够的请求体大小和传输时长。
4. 只有工作区恢复校验完成后才启用隔离运行。以原账号登录目标端，核对会话和工作区，再按 Lite 池容量分批启动实例。

也可点 **创建备份**，切到 **自选备份内容** 后选择账号、独立 Lite 实例、团队和专项。每包最多可分别勾选 8,192 个账号和 8,192 个独立 Lite 实例。勾选团队会一起包含其成员、实例会话和工作区。自选只核对所选实例和团队的停写状态，并从同一恢复点的只读快照读取所选工作区。

Lite 交付包通过流式方式处理实例目录，数据库记录允许合计 100 万行及 256 MiB，工作区流上限为 8 TiB。实际可用容量还取决于源、目标及中转卷的空间、文件数和传输时长。

<a id="teams-backup"></a>
### Teams 专项备份

交付包支持登记最多 1,024 个站内团队。成员支持 Hermes Lite、OpenClaw Lite 和两种类型混用。团队范围包含负责人、启用的本地管理员、成员及其实例记录、团队聊天、任务与流程历史和共享文件。每个团队使用目标端重新生成的运行配置和 Redis 凭据。同一环境登记了整站工作区快照时，整站备份及自选中的团队范围也会包含成员实例的原生会话和私有工作区。

#### 登记源端与目标端

1. 在源端逐个停止所选团队，等每个团队页面都显示停止已完成。记录各自的 Team ID、负责人 ID、停止操作 ID 和共享 PVC 名称。将所选团队的共享目录放入同一个独立快照副本 PVC，保持这些团队停止直到备份完成。
2. 在源端用 `source.team_backups` 数组逐个登记，每项填写 `team_id`、`user_id`、`source_claim`（原 Team 共享 PVC）、`stop_operation_id`、`snapshot_at`（RFC3339）及 `snapshot_claim_uid`（同一快照副本 PVC 的 UID）。`source.workspace_claim` 填已绑定的快照副本 PVC，卷内为每个团队保留 `teams/user-<用户 ID>/team-<团队 ID>-shared`。已有的单团队登记可继续使用 `source.team_backup`。应用登记工具生成的只读挂载，更新已有登记后重新运行准备任务。
3. 在目标端登记空恢复库、独立共享卷和 `target.runtime_activation`。为每位负责人建立 `<目标 namespace>-user-<负责人 ID>`，再应用登记工具生成的 Secret 和角色。用 `target.team_redis_secret` 指向目标 namespace 内的专用 Secret。键名为 `url`，值为含目标专用密码的 Redis Service URL，所用 Redis 数据库须为空。目标 Gateway Service 默认为 `clawmanager-gateway`，如有自定义名称，通过 `target.team_manager_service` 登记同 namespace 内的实际名称，端口为 9001。
4. Redis 与 CM 同 Pod 时，CM 启动期间就需要连到 Redis。在目标 namespace 中为 Redis Service 配置 `publishNotReadyAddresses: true`，选择器只指向隔离目标 Pod。若已使用现有内部 Service，给该 Service 添加同一设置，并保留登记的 Redis URL。可参考 [Redis Sidecar Service 示例](../deployments/k8s/system-backup-trial-team-redis-service.example.yaml)。
5. 启用入口后可以先登录验收。启动成员前，配置所需的 Lite 运行池，使其与目标 CM 使用同一个已登记共享根，并在目标 AI 网关核对原负责人至少有一个可用模型。同时恢复 AI 网关时，恢复前保持目标网关配置表为空。Hermes Web 的控制面地址使用目标 Gateway Service 的集群 DNS。使用受管代理策略的运行池还需要同 namespace 内的 `clawmanager-frontend` 内部 Service，选择器指向目标 CM Pod。 [Hermes Lite 运行池与内部服务](#hermes-lite-runtime-pool)

从单团队登记切换到多团队时，先从源端 Deployment 移除旧的 `trial-team-source` 挂载及对应 volume 声明，再应用新登记生成的挂载。

<a id="teams-restore-acceptance"></a>
#### 备份、恢复与验收

1. 在源端点 **创建备份**。默认的 **全部可备份内容** 自动包含已登记的团队。要指定团队，可切到 **自选备份内容**，按需组合账号、独立实例、团队和已登记的专项。较长的账号和实例清单可以分页，也可以按名称或 ID 筛选已加载的条目。整站备份遇到未登记的团队时，应先补齐团队登记。
2. 点 **创建备份**。等 **独立读回校验通过**，点 **下载备份交付包**。同一份 `.tar` 包含所选账号、普通实例的记录和启动配置，以及团队数据与共享文件。
3. 在目标管理入口点 **导入备份交付包**，上传原始 `.tar`。点 **检查此备份**，核对备份 ID、密文 SHA-256 和团队内容计数，再点 **恢复并启用隔离运行**。若已经完成恢复，在对应任务上点 **启用隔离运行入口**。 [目标端导入步骤](#import-backup-package)
4. 目标运行入口启用后，由原负责人在目标端重新登录。从团队列表打开已恢复的团队，核对成员、历史聊天和共享文件。
5. 点击 **启动团队** 前，由平台确认目标调度器已接管，且 Runtime 管理页面显示每种成员所需的运行池已在恢复库登记并有空闲容量。点 **启动团队** 后，等待团队显示运行中、所有成员在线，再提交一条新任务，检查成员能接收并回报结果。

#### 团队启动排查

| 页面或日志现象 | 检查和处理 |
| --- | --- |
| 已通过独立读回校验，页面提示 **尚未确认隔离运行入口** | 查看目标 Deployment 的滚动状态和最新 Pod 日志。确认运行入口已经启用，且对应的备份 ID 与本次恢复一致后，可直接打开目标入口的 `/login?restored=1`，用恢复的账号登录。 |
| 团队持续启动中，运行池没有收到分配 | 检查目标 namespace 内 `clawmanager-controlplane-leader` 和 `clawmanager-runtime-scheduler` 两个 Lease，确认均由当前目标 CM 持有且持续续租。旧登记缺少任一 Lease 或对应权限时，重新应用登记工具生成的目标资源。 |
| 运行池 Pod 已就绪，但 Runtime 管理页面没有已登记的池或空闲容量 | 运行池切换到恢复库后需要重新登记。若旧 Pod 仍在使用切换前的登记，平台管理员确认无运行任务或实例绑定后，可重建目标试行环境的空闲运行池 Pod。等所需类型均重新登记且有空闲容量，再继续启动。 |
| Hermes 因控制面地址或代理报错无法启动 | 核对 Hermes Web 使用的目标 Gateway DNS、Gateway Endpoints 是否指向当前目标 CM Pod，以及目标 CM 服务账号是否可读取该 Service 对应的 Endpoints。使用受管代理策略时，同时核对 `clawmanager-frontend` 的选择器。 |
| 启动仍被前一次操作占用，或提示缺少停止证明 | 核对受影响成员、原启停操作和日志，保留系统的启停保护。若旧试行目标无法完成该操作，由平台在获准后用同一备份在干净的隔离目标重新恢复，核对运行池和服务后再启动。更换目标集群、namespace 或导入卷时，按第 5.5 节更新登记并重新下载交付包。 |

<a id="ai-gateway-backup"></a>
### AI 网关专项备份

交付包包含模型和供应商目录、模型组及路由设置、模型价格和能力配置、现有模型的 Runtime 别名，以及包内账号的模型访问授权。交付包中的模型 ID 保持不变。调用和成本历史、审计、客户端 API Key、预算流水、运行中请求和上游密钥值由各环境各自管理。

1. 在试行登记文件中设置 `source.ai_gateway_backup: true`，按现有流程更新登记并重新执行源端准备任务，让备份账号获得网关配置表的只读权限。目标恢复库使用当前试行镜像的迁移结构。包含 AI 网关的交付包要求目标恢复库的网关配置表为空。
2. 在源端 **备份** 页点 **创建备份** 并选择备份范围。在 **自选范围** 勾选 **AI 网关**，可同时勾选账号、实例和团队。组合范围需包含一个启用的本地管理员，团队备份已包含该账号。仅勾选 AI 网关时，系统会自动带上一个启用的本地管理员。点 **创建备份**，等独立读回校验通过后下载一个交付包。
3. 在目标端导入交付包，点击 **检查此备份**，核对 `llm_models`、`llm_model_user_grants` 等配置表的计数，点击 **恢复并启用隔离运行**。 [目标端导入步骤](#import-backup-package)
4. 用恢复的管理员账号登录目标运行入口，打开 **AI 网关**。核对上游地址、模型和路由设置。模型的 Kubernetes Secret 引用使用目标 namespace 中同名、同键的 Secret。请为目标端准备该 Secret，或在模型设置中更换引用。使用内联 API Key 的模型和需要认证的路由分类器在目标页面重新配置凭据。
5. 用具有模型访问权的恢复账号打开目标端 AI 网关，向一个已恢复模型发起请求并确认收到响应。外部客户端在目标端新建 Gateway API Key 后切换到目标地址。 [AI 网关操作手册](aigateway-operation-guide_cn.md)

<a id="skill-hub-backup"></a>
### Skill Hub 专项备份

交付包包含当前版本已有安装包的公开和私有技能、仍有安装包的历史版本、扫描记录、标签和安装包原件。系统自动包含技能所有者和发布者的账号，保留原有可见范围。仅勾选 Skill Hub 时，还会包含一个启用的本地管理员。仅在实例工作区发现且尚未生成安装包的技能随实例文件流程处理，实例安装和打包任务在目标端重新发起。

1. 在试行登记文件设置 `source.skill_hub_backup: true`。给目标端准备独立可写的 POSIX PVC，并将其名称写入 `target.skill_hub_claim`。归档卷、实例工作区卷和 Skill Hub 卷分别使用独立 PVC。按现有流程更新两端登记和目标应用挂载，重新执行源端准备任务以更新数据库只读权限。
2. 在 **选择备份内容** 勾选 **Skill Hub**，或选 **全部可备份内容**。点 **创建备份**。源端从现有 Skill Hub 对象存储读取安装包并按数据库记录核对大小和 SHA-256。每次最多 128 个不同的安装包，单包最多 32 MiB，安装包总计最多 64 MiB。出现校验错误时，先在源端确认对应版本可以正常下载，再重跑备份。
3. 下载交付包，在目标端导入并检查。核对 `skills`、`skill_versions` 和 `skill_blobs` 计数。目标恢复库可以保留迁移创建的内置标签，其他 Skill Hub 数据需要为空。点击 **恢复并启用隔离运行**，目标端会把安装包写入专用 PVC，并核对写入结果。 [目标端导入步骤](#import-backup-package)
4. 用恢复账号登录，打开 **Skill Hub**。确认公开技能可浏览、私有技能仍归原所有者，核对版本和标签。从目标端下载一个已恢复版本，再把它安装到一个已运行的兼容实例，并在实例详情中核对安装结果。 [Skill Hub 使用指南](skill-hub-guide.md)

<a id="platform-resources-backup"></a>
### 平台资源管理专项备份

交付包包含系统镜像目录、安全扫描配置、最近 50 个已结束的扫描任务及其报告、最近 500 条通用管理审计索引。审计保留操作、资源、时间和包内操作人。出站例外随对应的账号和实例一起备份，恢复后的规则初始为停用。单独勾选平台资源管理时，系统会带上一个启用的本地管理员。

1. 在试行登记文件设置 `source.resources_backup: true`，按现有流程更新登记并重新执行源端准备任务，以授予资源表的只读权限。使用独立的空恢复库。恢复该专项会用交付包中的目录替换恢复库的初始系统镜像设置。
2. 在源端点 **创建备份** 并选择备份范围，勾选 **平台资源管理**。如需备份某账号或实例的出站例外，同时选中相应账号或实例。点击 **创建试行备份**，校验通过后下载一个交付包。
3. 在目标端按第 5 节导入、检查并恢复。核对 `system_image_settings`、`egress_private_exceptions`、`security_scan_reports` 和 `audit_logs` 等表的计数。 [目标端导入步骤](#import-backup-package)
4. 用恢复的管理员账号登录目标运行入口，从管理菜单打开 **平台设置**、**扫描报告** 和 **出站例外** 核对数据。用目标端扫描器的配置和凭据发起一次新扫描。出站规则按目标网络核对后启用。需要升级运行池镜像时，使用 ClawManager 的 Runtime 升级流程。 [Runtime 升级工具](../tools/runtime-upgrade/README.md)

### OpenClaw 配置中心、自定义团队模板与站点策略

沿用现有的 **选择备份内容** 和交付包。更新两端登记文件后重新执行准备任务，授予源备份账号相应的只读权限。

| 登记项 | 页面选择 | 包内数据 |
| --- | --- | --- |
| `source.openclaw_config_backup: true` | **Skill Hub**，需要同时登记 `source.skill_hub_backup` 和目标 Skill Hub 卷 | 包内账号的 OpenClaw 配置资源、组合、资源顺序和关联技能。技能需要有可导出的安装包。 |
| `source.site_settings_backup: true` | **平台资源管理**，需要同时登记 `source.resources_backup` | 包内账号的站内自定义团队模板、企业 LDAP 配置、北向站点设置和调用方策略，以及网关风控规则。 |

恢复后用原账号在配置中心打开组合并编辑，核对关联技能，再按需重新下发。渠道和计划任务初始停用。LDAP 和北向对接初始停用，北向监听端口由目标端配置。内联配置中的常见凭据字段会在导出时清理，LDAP 绑定密码需要在目标端重新配置。**全部可备份内容** 同样包含已登记的扩展。

## 5. 在目标端导入并恢复

平台完成 5.1 至 5.4 的目标端配置后，ClawManager 管理员按 5.5 导入和恢复。只需要验证恢复内容时，到 5.5 即可。需要用恢复的账号登录并启动实例或团队时，继续执行 5.6。

### 5.1 核对登记，建立目标管理入口

沿用源端使用的 `trial-registration.json`。同集群跨 namespace 时，两端使用相同的集群标识和不同的 namespace。跨集群时，分别填写实际集群标识。以下 PowerShell 命令在试行版代码仓库根目录执行，使用目标集群的 `kubectl` context。

```powershell
$targetContext = '<目标集群的 kubectl context>'
$targetDeploy = '<目标 CM Deployment 名>'
$targetContainer = '<目标 CM 容器名>'
$targetConfig = '.\trial-registration.json'
$targetRegister = '.\scripts\system-backup-trial-register.py'
$target = (Get-Content -Raw -LiteralPath $targetConfig | ConvertFrom-Json).target

$targetNs = $target.namespace
$targetJob = $target.prepare.job_name
$targetRestoreDb = $target.prepare.database

# 首次安装，且目标 namespace 尚未创建时执行
kubectl --context $targetContext create namespace $targetNs
# 已有 namespace 时，核对实际目标
kubectl --context $targetContext get namespace $targetNs
```

目标端涉及两个库。

| 用途 | 配置位置 |
| --- | --- |
| 管理入口库 | 目标 CM 正常安装时使用的 `DB_HOST`、`DB_NAME` 等配置。先用该库启动 CM，管理员在这个入口登录、上传并执行恢复。库名使用普通安装库名，例如 `clawmanager_trial_admin`。 |
| 恢复业务库 | `target.prepare.database` 指定的独立空库，名称以 `cm_drill_trial_` 开头。由准备 Job 安装试行恢复结构，恢复时写入源端用户和实例。 |

先在登记文件中核对 `target.artifact_claim` 和它的 StorageClass、`target.instance_storage_class`、恢复读写 Secret 名、准备 Job 的数据库 UUID。带聊天记录或文件的备份还要登记 `target.workspace_claim` 及其 StorageClass。计划恢复后登录运行入口时，提前登记 `target.runtime_secret`。

用平台的常规安装流程创建目标 CM。目标部署使用 `target.image` 的完整 digest 镜像、`target.service_account` 指定的服务账号，以及独立的管理入口库、登录密钥和观测日志持久卷。若平台通过清单安装，应用已经按目标 namespace 定制的清单：

```powershell
$targetInstallManifest = '<目标端安装清单路径>'
kubectl --context $targetContext -n $targetNs apply -f $targetInstallManifest
kubectl --context $targetContext -n $targetNs rollout status "deployment/$targetDeploy"
kubectl --context $targetContext -n $targetNs get deployment $targetDeploy `
  -o 'custom-columns=SA:.spec.template.spec.serviceAccountName,CONTAINERS:.spec.template.spec.containers[*].name,IMAGES:.spec.template.spec.containers[*].image'
```

管理入口库启用了 CM 的数据库 TLS 固定配置时，`DB_TLS_CA_FILE` 指向容器内只读的规范绝对路径普通文件，`DB_TLS_CA_SHA256` 使用该文件原始字节的 SHA-256，`DB_TLS_SERVER_NAME` 匹配数据库证书的 SAN。使用 ConfigMap 提供 CA 时，可用只读单文件 `subPath` 挂载得到普通文件。

确认目标管理员已能登录。启用页面上传需要 Pod 的 `spec.securityContext.fsGroup` 与 `target.prepare.volume_group` 一致，`hostPID` 和 `shareProcessNamespace` 均保持关闭。在平台发布配置中设置这些字段。直接管理 Deployment 且只需补充 `fsGroup` 时，可使用下面的命令：

```powershell
@{spec = @{template = @{spec = @{securityContext = @{
    fsGroup = [int]$target.prepare.volume_group
}}}}} | ConvertTo-Json -Depth 8 | Set-Content -Encoding ascii .\trial-target-pod-group.json

kubectl --context $targetContext -n $targetNs patch deployment $targetDeploy `
  --type=merge --patch-file .\trial-target-pod-group.json
kubectl --context $targetContext -n $targetNs rollout status "deployment/$targetDeploy"
```

### 5.2 创建空恢复库和目标端存储，配置凭据

由 DBA 在**独立于源库的目标 MySQL 实例**上创建空恢复库。以下示例使用 MySQL 客户端的 `--login-path`。提前通过 `mysql_config_editor` 或平台凭据管理配置目标 DBA 登录方式，并提供匹配目标 MySQL TLS 证书的 CA。先查服务器 UUID，再建库。 [MySQL TLS 连接选项](https://dev.mysql.com/doc/refman/8.4/en/connection-options.html)

```powershell
$targetDbaLogin = '<目标 DBA 的 MySQL login-path>'
$targetCaFile = '<目标 MySQL 的 CA bundle PEM 文件路径>'
$targetOwnerDsnFile = '<目标恢复库准备账号的受保护 DSN 文件路径>'

$targetMysqlArgs = @("--login-path=$targetDbaLogin", '--ssl-mode=VERIFY_IDENTITY', "--ssl-ca=$targetCaFile")
$actualUuid = mysql @targetMysqlArgs --batch --skip-column-names --execute 'SELECT @@server_uuid'
if ($LASTEXITCODE -ne 0 -or $actualUuid -ne $target.prepare.server_uuid) {
    throw '实际连接的目标 MySQL UUID 与登记不符'
}
if ($targetRestoreDb -cnotmatch '^cm_drill_trial_[a-z0-9_]+$') {
    throw '恢复库名称必须以 cm_drill_trial_ 开头'
}

# 恢复库尚未创建时执行
mysql @targetMysqlArgs --execute "CREATE DATABASE $targetRestoreDb CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"
# 准备 Job 首次运行前应返回 0
mysql @targetMysqlArgs "--database=$targetRestoreDb" --execute 'SELECT COUNT(*) AS tables_present FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()'
```

准备账号要能在目标恢复库执行镜像内置的迁移，并能创建、解锁恢复账号和授予所需权限。它的 DSN 应指向 `$targetRestoreDb`，远程 MySQL 使用 `用户:密码@tcp(MySQL地址:3306)/恢复库名?tls=true` 形式。准备 Job 将生成恢复写账号和用于独立校验的只读账号。登记了 `target.runtime_secret` 时，还会生成独立的运行账号。

目标端至少需要专用导入 PVC。恢复 workspace 文件或 Hermes 聊天时，还需要独立的目标 workspace PVC。以下是动态供卷示例，容量按本次交付包及要恢复的内容调整，访问模式按实际存储能力选取。CM 与准备 Job 都需访问相关 PVC。`target.instance_storage_class` 用于恢复后创建实例自身的存储。

```powershell
$targetClaims = @(
    @{ name = $target.artifact_claim; storageClass = $target.artifact_storage_class; size = '2Gi' }
)
if ($target.workspace_claim) {
    $targetClaims += @{ name = $target.workspace_claim; storageClass = $target.workspace_storage_class; size = '10Gi' }
}

# 仅在需要创建 PVC 时执行。示例采用支持 ReadWriteMany 的 StorageClass
foreach ($claim in $targetClaims) {
    @{
        apiVersion = 'v1'
        kind = 'PersistentVolumeClaim'
        metadata = @{ name = $claim.name; namespace = $targetNs }
        spec = @{
            storageClassName = $claim.storageClass
            accessModes = @('ReadWriteMany')
            resources = @{ requests = @{ storage = $claim.size } }
        }
    } | ConvertTo-Json -Depth 8 | kubectl --context $targetContext -n $targetNs apply -f -
    if ($LASTEXITCODE -ne 0) { throw "创建目标 PVC $($claim.name) 失败" }
}
kubectl --context $targetContext -n $targetNs get pvc

# 凭据和 CA 资源首次创建时执行
kubectl --context $targetContext -n $targetNs create secret generic `
  $target.prepare.owner_dsn_secret "--from-file=dsn=$targetOwnerDsnFile"
kubectl --context $targetContext -n $targetNs create configmap `
  $target.prepare.ca_configmap "--from-file=ca-bundle.crt=$targetCaFile"
```

### 5.3 创建目标准备 Job 并配置解密密钥

```powershell
# 首次创建占位 Secret，准备 Job 会填充对应凭据
py -3 -B $targetRegister --config $targetConfig --side target placeholders |
  kubectl --context $targetContext -n $targetNs create -f -

py -3 -B $targetRegister --config $targetConfig --side target render |
  kubectl --context $targetContext -n $targetNs apply -f -

kubectl --context $targetContext -n $targetNs get job $targetJob -o json |
  py -3 -B $targetRegister --config $targetConfig --side target profile --job - |
  kubectl --context $targetContext -n $targetNs apply -f -
```

Job 此时处于挂起状态。内网镜像仓库需要认证时，给目标准备 Job 的服务账号配置镜像拉取凭据。

- **同集群跨 namespace**。使用第 2.3 节源端登记已生成的权限。源端完成 **准备备份环境** 后，目标准备 Job 会按该权限读取源端试行密钥并写入目标 Secret。
- **跨集群**。源端准备完成后，由平台通过独立的密钥管理渠道交付匹配的试行密钥。在启动目标 Job 前把它写入已经创建的目标 `key_secret`。通过既有密钥同步流程写入时，数据字段为 `key`，原值为 64 个十六进制字符。手动配置时，可用下列命令从受保护的交付文件读取。命令把密钥通过标准输入交给 `kubectl`。

```powershell
$targetKeyFile = '<通过独立渠道交付的受保护密钥文件路径>'
$targetKey = (Get-Content -Raw -LiteralPath $targetKeyFile).Trim()
if ($targetKey -notmatch '^[0-9a-fA-F]{64}$') { throw '试行密钥格式错误' }

@{
    apiVersion = 'v1'
    kind = 'Secret'
    metadata = @{ name = $target.key_secret; namespace = $targetNs }
    data = @{ key = [Convert]::ToBase64String([Text.Encoding]::ASCII.GetBytes($targetKey)) }
} | ConvertTo-Json -Depth 5 |
    kubectl --context $targetContext -n $targetNs apply --server-side -f -
$targetKeyResult = $LASTEXITCODE
Remove-Variable targetKey
if ($targetKeyResult -ne 0) { throw '写入目标试行密钥失败' }
```

已填充的密钥 Secret 要保留。解密材料和 `.tar` 交付包分别交付。 [Kubernetes Server-Side Apply](https://kubernetes.io/docs/reference/using-api/server-side-apply/)

### 5.4 配置上传接收器和内容恢复

登记了 `native_history` 时，先应用脚本生成的目标 ConfigMap。目标 CM 的 `app-patch` 会同时配置对应的会话恢复容器。

```powershell
py -3 -B $targetRegister --config $targetConfig --side target native-history-script |
  kubectl --context $targetContext -n $targetNs apply -f -
```

用 `--artifact-import` 生成目标 CM 补丁。它添加目标上传接收器、归档 PVC 和环境配置。接收器写入导入卷，CM 从只读挂载校验和恢复。Helm 或 GitOps 管理的环境把补丁描述的配置合入原发布配置后发布。直接管理 Deployment 时执行以下命令。

```powershell
$targetPatchFile = '.\trial-target-app-patch.json'

$targetPatch = kubectl --context $targetContext -n $targetNs get deployment $targetDeploy -o json |
  py -3 -B $targetRegister --config $targetConfig --side target app-patch `
    --deployment - --container $targetContainer --artifact-import

if ($LASTEXITCODE -ne 0 -or -not $targetPatch) { throw '生成目标 Deployment 补丁失败' }
$targetPatch | Set-Content -LiteralPath $targetPatchFile -Encoding ascii

kubectl --context $targetContext -n $targetNs patch deployment $targetDeploy `
  --type=json --patch-file $targetPatchFile
kubectl --context $targetContext -n $targetNs rollout status "deployment/$targetDeploy"
```

如果补丁应用时遇到 Deployment 版本变更，重新获取 Deployment 并生成补丁。入口经过反向代理时，上传请求体大小和超时需允许本次交付包通过。

登记了 `target.workspace_claim` 后，补丁会自动挂载目标工作区，并配置 `SYSTEM_BACKUP_TRIAL_WORKSPACE_FILES_TARGET_ROOT`。交付包包含 Hermes 聊天时，还需在目标 CM Pod 内启用 Hermes 恢复适配器，使用与源端采集兼容且固定摘要的 Hermes 镜像。先创建脚本 ConfigMap：

```powershell
kubectl --context $targetContext -n $targetNs create configmap trial-target-hermes `
  --from-file=history.py=.\scripts\system-backup-trial-hermes-history.py
```

将以下配置合入目标 Deployment。直接管理 Deployment 时，保存为 `trial-target-hermes-patch.yaml`，替换 CM 容器名、镜像和运行 UID/GID 后应用。适配器和 CM 使用补丁已配置的 `trial-app-workspace` 卷。UID 需能按目标 Hermes 实例的身份写入工作区，GID 与 `target.prepare.volume_group` 一致。

```yaml
spec:
  template:
    spec:
      volumes:
        - name: trial-target-hermes-script
          configMap:
            name: trial-target-hermes
        - name: trial-target-hermes-socket
          emptyDir: {}
        - name: trial-target-hermes-no-token
          emptyDir: {}
      containers:
        - name: <CM 容器名>
          env:
            - name: SYSTEM_BACKUP_TRIAL_HERMES_HISTORY_TARGET_ROOT
              value: /var/run/clawmanager-trial/workspace
            - name: SYSTEM_BACKUP_TRIAL_HERMES_HISTORY_SOCKET
              value: /run/trial-history/history.sock
          volumeMounts:
            - name: trial-target-hermes-socket
              mountPath: /run/trial-history
              readOnly: true
        - name: trial-target-hermes-history
          image: <兼容的 Hermes 镜像@sha256:摘要>
          command: ["/opt/hermes-agent/.venv/bin/python", "-B", "/trial-script/history.py"]
          args: ["serve", "--workspace-root", "/var/run/clawmanager-trial/workspace", "--socket", "/run/trial-history/history.sock"]
          env:
            - name: PYTHONPATH
              value: /opt/hermes-agent
          securityContext:
            runAsNonRoot: true
            runAsUser: <目标 Hermes 工作区 UID，整数>
            runAsGroup: <target.prepare.volume_group，整数>
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities:
              drop: ["ALL"]
            seccompProfile:
              type: RuntimeDefault
          volumeMounts:
            - name: trial-target-hermes-script
              mountPath: /trial-script
              readOnly: true
            - name: trial-target-hermes-socket
              mountPath: /run/trial-history
            - name: trial-app-workspace
              mountPath: /var/run/clawmanager-trial/workspace
            - name: trial-target-hermes-no-token
              mountPath: /var/run/secrets/kubernetes.io/serviceaccount
```

```powershell
kubectl --context $targetContext -n $targetNs patch deployment $targetDeploy `
  --type=strategic --patch-file .\trial-target-hermes-patch.yaml
kubectl --context $targetContext -n $targetNs rollout status "deployment/$targetDeploy"
```

<a id="import-backup-package"></a>
### 5.5 在目标页面准备、导入和恢复

1. 打开目标管理入口的 **备份**（`/admin/backups/records`）。点击 **检查环境就绪状态**，展开 **查看源和目标配置**，确认当前是登记的目标端。
2. 首次点击 **准备备份环境**。等待 Job 完成，再检查目标库读写权限、解密密钥、导入卷和上传接收器。需要在命令行跟踪 Job 时可执行以下命令。

   ```powershell
   kubectl --context $targetContext -n $targetNs wait --for=condition=complete "job/$targetJob" --timeout=10m
   kubectl --context $targetContext -n $targetNs logs "job/$targetJob"
   ```

3. 点击 **导入备份交付包**，选择源端下载的原始 `.tar`。页面会填入备份 ID，并绑定源端的密文摘要。
4. 点击 **检查此备份**，核对备份 ID、密文 SHA-256 和预期内容，确认显示 **产物读回和恢复内容预检通过**。
5. 目标已登记运行入口时，点击 **恢复并启用隔离运行**。恢复校验通过后，系统更新已登记的目标 Deployment，页面等待启动并核对备份 ID 和目标 namespace，然后跳转到登录页。仅登记了恢复管理端时，点击 **恢复到隔离环境**，等待 **独立读回校验通过**。记录恢复任务 ID 和备份 ID。

已登记运行入口的 Lite 整站试用目标，在恢复另一份备份前，可点击 **清空隔离恢复数据** 并确认。系统清除隔离库里已恢复的业务数据和相应工作区，保留数据库结构、恢复管理入口和已导入的备份包。如果清空中断，修复页面提示的问题，再点 **继续清空恢复数据**。清空完成后，选择备份 ID，再点 **检查此备份** 和 **恢复并启用隔离运行**。目标已启用隔离运行入口时，请联系平台管理员重新准备试用目标。

交付包读回成功后，**实例启动前置检查** 汇总检查结果，可以按运行时和检查原因筛选，再点实例的 **详情**。例如运行池副本数为 0、专属卷未绑定或 Pro 记录指向 Lite 镜像。结果标为 **待核对** 时，由平台确认实际运行配置。含非默认 OpenClaw Agent 会话的备份会提示核对 Agent 登记。处理启动缺项后再启动对应实例，数据恢复仍按交付包和目标卷的校验结果执行。

已有目标升级后重新应用第 5.3 节生成的登记资源，可补齐针对标准运行池 Deployment 和已登记工作区 PVC 的只读权限。自定义运行池需给目标管理账号配置对应名称的读取权限。

同集群跨 namespace 和跨集群均可导入同一种 `.tar`，导入成功后即可预检。交付包绑定导出时登记的源端和目标端。若换了目标集群、namespace 或导入卷，先在源、目标两端更新登记并核对配置，再从源端为新目标重新下载交付包。核对重新导出的备份 ID 和密文 SHA-256 与原备份一致。通过其他方式传输备份原件时，在源端展开 **单独传输备份原件** 下载交接单。将同一备份的 `.trial` 密文和 `.receipt` 回执放入目标导入卷，再在目标端展开 **已有备份原件**，点击 **选择恢复交接单** 导入 JSON。

### 5.6 使用恢复的账号和实例

要用恢复后的账号登录，需要启用隔离运行入口。平台可另行发布运行入口，或在保留管理入口配置的前提下，把本次试行的目标 CM 切换到运行模式。以下示例是切换目标 CM 的配置。

需要让旧版和新版两个运行入口同时工作时，分别使用独立的运行 namespace 和工作区。运行调度器在各自 namespace 使用固定的 `clawmanager-runtime-scheduler` Lease。

确认 5.5 的恢复校验已通过，且目标登记包含 `runtime_secret`。保留目标只读归档挂载、密钥、恢复复核账号和所需工作区。Kubernetes namespace、实例 namespace、实例与工作区 StorageClass 都要符合目标登记。运行配置关闭企业认证、Northbound、IEI 和旧备份功能开关。为目标运行入口配置自己的访问地址。目标环境尚未部署运行池时，按 5.7 接入并启用调度。使用支持隔离运行模式的试行镜像。运行账号只授予目标业务库的 SELECT、INSERT、UPDATE 和 DELETE。该模式只配置历史归档读服务，跳过月表 DDL 和归档维护任务。

要从页面启用，在 `target.runtime_activation` 填写目标 Deployment 的 `deployment`、当前 `uid` 和 CM 容器的 `container`。登记脚本只授予该 Deployment 的读取和补丁权限。运行入口需要可写的目标工作区和运行账号 Secret。已完成恢复时，也可在对应任务上单独点击 **启用隔离运行入口**。入口启用后，用备份内的恢复账号重新登录，进入 **恢复结果**，然后按[恢复验收](#restore-acceptance)启动和核对实例。

已按 5.7 配置目标运行池并核对目标范围时，可在 `target.runtime_activation` 设置 `enable_runtime_pools: true`，启用隔离入口时一起开启运行池调度。该项默认为 `false`。

#### 由平台手工启用隔离运行入口

直接管理 Deployment 时，将以下配置保存为 `trial-target-runtime-patch.yaml`。替换 CM 容器名、备份 ID、恢复库、目标 namespace、StorageClass 和运行 Secret。以下示例包含工作区卷。把 `RUNTIME_WORKSPACE_PVC_CLAIM` 的值替换为 `target.workspace_claim`，`RUNTIME_WORKSPACE_ROOT` 使用 5.4 的挂载路径。仅恢复账号和实例且未登记工作区卷时，去掉 `RUNTIME_WORKSPACE_PVC_CLAIM` 这一项，并把 `RUNTIME_WORKSPACE_ROOT` 指向目标运行配置已有的工作区挂载。环境变量在原 Deployment 中通过 `valueFrom` 注入时，应用这些新值前移除对应的旧引用。

```yaml
spec:
  template:
    spec:
      volumes:
        - name: trial-runtime-dsn
          secret:
            secretName: <target.runtime_secret>
            defaultMode: 288
            items:
              - key: dsn
                path: dsn
      containers:
        - name: <CM 容器名>
          env:
            - name: DB_NAME
              valueFrom: null
              value: <target.prepare.database>
            - name: K8S_NAMESPACE
              value: <目标 namespace>
            - name: RUNTIME_NAMESPACE
              value: <目标 namespace>
            - name: K8S_STORAGE_CLASS
              value: <target.instance_storage_class>
            - name: K8S_INSTANCE_STORAGE_CLASS
              value: <target.instance_storage_class>
            - name: K8S_WORKSPACE_STORAGE_CLASS
              value: <target.instance_storage_class>
            - name: RUNTIME_WORKSPACE_ROOT
              value: /var/run/clawmanager-trial/workspace
            - name: RUNTIME_WORKSPACE_PVC_CLAIM
              value: <target.workspace_claim>
            - name: AUTH_ENTERPRISE_ENABLED
              value: "false"
            - name: CLAWMANAGER_NORTHBOUND_ENABLED
              value: "false"
            - name: IEISYSTEM_SSO_ENABLED
              value: "false"
            - name: SYSTEM_BACKUP_SQL_GATE_SCOPE
              value: ""
            - name: SYSTEM_BACKUP_READ_SESSIONS_ENABLED
              value: "false"
            - name: SYSTEM_BACKUP_READ_LIVE_ENABLED
              value: "false"
            - name: SYSTEM_BACKUP_CONFIG_MUTATION_ENABLED
              value: "false"
            - name: SYSTEM_BACKUP_V2_EXECUTION_ENABLED
              value: "false"
            - name: SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID
              value: "<恢复已验证的备份 ID>"
            - name: SYSTEM_BACKUP_TRIAL_RUNTIME_DSN_FILE
              value: /var/run/trial-runtime/dsn
          volumeMounts:
            - name: trial-runtime-dsn
              mountPath: /var/run/trial-runtime
              readOnly: true
```

```powershell
kubectl --context $targetContext -n $targetNs patch deployment $targetDeploy `
  --type=strategic --patch-file .\trial-target-runtime-patch.yaml
kubectl --context $targetContext -n $targetNs rollout status "deployment/$targetDeploy"
```

目标运行入口首次启动时会核对恢复后的业务库。确认 `/api/v1/trial-runtime` 返回本次备份 ID，再在 **AI 网关 → 模型** 为恢复账号配置可用的聊天模型。

使用恢复后的账号在目标运行入口登录，按[恢复验收](#restore-acceptance)核对实例与内容。可以再用另一个普通账号核对实例访问范围。

<a id="hermes-lite-runtime-pool"></a>
### 5.7 空目标环境接入 Hermes Lite 运行池

同一份备份里选中的实例会随本次任务一起恢复，保留各自的类型和模式。运行依赖按类型配置。以下命令用于 Hermes Lite。目标包含 OpenClaw Lite、OpenCode Lite 或 DeepSeek Harness Lite 时，分别按标准部署清单配置对应的池。按现场使用的类型和模式抽样启动，再核对本次备份有纳入的聊天和文件。

目标 CM 的 `RUNTIME_WORKSPACE_ROOT`、运行池的 `RUNTIME_WORKSPACE_ROOT` 和运行池的 `workspaces` 卷挂载路径使用同一个绝对路径。迁移到不同的挂载路径时，登记 `target_project_root` 使用目标运行池中的绝对路径，并保留项目在卷内的相对路径。例如源端项目为 `/workspaces/opencode/user-7/instance-13/home/workspace/demo`，目标卷挂载在 `/var/run/clawmanager-trial/workspace` 时，目标项目为 `/var/run/clawmanager-trial/workspace/opencode/user-7/instance-13/home/workspace/demo`。

登记了 OpenClaw Lite 或 DeepSeek Harness Lite 的会话或工作区文件时，恢复管理端会将卷挂载到 `/run/clawmanager-trial/workspace`。目标运行配置和项目根都使用这个前缀。OpenClaw 启动时会检查工作区各级父目录，DeepSeek Harness 按项目的实际路径查找会话。

恢复后的实例初始为 **停止**。空目标环境需要先配置运行池，账号登录、实例启动和内容读取才构成完整验收。5.4 的 Hermes 恢复适配器负责恢复聊天数据。这里的 `hermes-runtime` 是供调度器启动实例的独立 Deployment。

以下 PowerShell 示例接续 5.1 和 5.6 的变量，`$targetDeploy` 指向目标**运行入口**的 Deployment。由 Helm 或 GitOps 管理时，把下面的资源和环境变量合入目标发布配置。目标已有同类型池时，核对工作区、凭据、镜像和回连配置，复用已就绪的目标池。

#### 准备目标工作区、内部服务和凭据

- 目标 CM、Hermes 恢复适配器和运行池使用同一个 `target.workspace_claim`。运行池和 CM 必须使用同一个 PVC，并把 PVC 挂到**相同的绝对路径**。调度器会把 CM 中的实例工作区绝对路径传给运行池。存储需支持两类 Pod 的访问方式，并保留已恢复文件的 UID/GID。
- Lite 整站恢复的共享卷使用一致的 `fsGroup`。存储支持 `fsGroupChangePolicy` 时，目标 CM 和挂载同一卷的运行池都使用 `OnRootMismatch`，并保持卷根目录的组和权限匹配，避免重启时递归改写已恢复文件的权限。
- 使用池 Pod 能访问的 **目标 CM 内部 Service**。标准部署使用 HTTP 9001。核对 Service 的 EndpointSlice 指向目标运行入口。导入管理入口独立部署时，运行池回连运行入口。启用新版的受管代理策略时，目标 namespace 还要有名为 `clawmanager-frontend` 的 Service，其选择器指向目标 CM Pod，调度器用它发现需信任的代理地址。
- CM 和池从同一个目标 Secret 读取控制 token 和上报 token。平台已有对应的 Secret 时可复用。需要手动创建时，从受保护的文件导入目标专用凭据。
- 准备目标可访问的独立 Redis，供 CM 运行协调使用。通过 Secret 给 CM 配置 `PLATFORM_REDIS_URL`，已有对应目标 Secret 时可沿用。
- 首次启动前，在目标运行入口的 **AI 网关 → 模型**（`/admin/models`） 保存并启用可用的聊天模型，确认实例归属的恢复账号有使用权限。试行备份会保留实例启动配置中的模型名称或引用，平台模型目录（`llm_models`）、其中的提供商凭据和访问策略需要在目标单独配置。实例显式引用某个模型时，核对目标可用的模型标识。模型网关地址使用目标内部服务。

```powershell
$poolName = 'hermes-runtime'
$poolSecret = 'trial-hermes-runtime-agent'
$poolImage = '<目标集群可拉取的 Hermes Lite 镜像@sha256:摘要>'
$poolWorkspace = $target.workspace_claim
$poolWorkspaceRoot = '<目标 CM 的 RUNTIME_WORKSPACE_ROOT，使用 5.6 的实际路径>'
$poolCmService = '<目标运行入口的 Kubernetes Service 名>'
$poolCmUrl = "http://$poolCmService.$targetNs.svc.cluster.local:9001"
$poolProxyCidrs = '<覆盖目标 CM 代理 Pod IP 的受信 CIDR>'
$poolControlFile = '<目标控制 token 文件路径，单行无结尾换行>'
$poolReportFile = '<目标上报 token 文件路径，单行无结尾换行>'
$poolRedisSecret = 'trial-runtime-redis'
$poolRedisKey = 'redis-url'
$poolRedisFile = '<目标 Redis URL 文件路径，单行无结尾换行>'

# 目标 CM 监听标准 API 端口且还没有内部 Service 时，先创建
# kubectl --context $targetContext -n $targetNs expose deployment $targetDeploy --name=$poolCmService --type=ClusterIP --port=9001 --target-port=9001

$poolFrontendPort = '8443' # 按目标 CM 实际 HTTPS 端口调整
# 尚无 clawmanager-frontend Service 时执行，选择器继承自目标 CM Deployment
# kubectl --context $targetContext -n $targetNs expose deployment $targetDeploy --name=clawmanager-frontend --type=ClusterIP --port=443 --target-port=$poolFrontendPort

kubectl --context $targetContext -n $targetNs get svc clawmanager-frontend
kubectl --context $targetContext -n $targetNs get pvc $poolWorkspace
kubectl --context $targetContext -n $targetNs get svc $poolCmService
kubectl --context $targetContext -n $targetNs get endpointslice -l "kubernetes.io/service-name=$poolCmService"

# 仅在首次创建时执行
kubectl --context $targetContext -n $targetNs create secret generic $poolSecret `
  "--from-file=runtime-agent-control-token=$poolControlFile" `
  "--from-file=runtime-agent-report-token=$poolReportFile"

# 尚未配置目标 Redis URL Secret 时执行
kubectl --context $targetContext -n $targetNs create secret generic $poolRedisSecret "--from-file=$poolRedisKey=$poolRedisFile"
```

网络策略应允许池 Pod 访问目标 CM API，以及目标 CM 访问运行池的 Agent 19090 和所配置的网关端口。保留目标 namespace 的 DNS 通路。新版 Hermes Lite 要求 `CLAWMANAGER_BACKEND_URL` 使用 Kubernetes Service DNS。Agent 报 `clock_reference_unavailable` 时，从运行池所在网络对同一地址执行 `curl -I --noproxy '*' --max-time 3 <目标 CM Service URL>`，检查是否收到 HTTP `Date`，并核对连接用的协议、端口和节点时间。受信 CIDR 按实际代理流量填写。运行池需要私有仓库凭据时，在其 Pod 发布配置中添加 `imagePullSecrets`。

#### 核对目标调度权限

标准安装已有目标调度权限时，复用现有绑定。缺少基本权限时，给登记的目标 CM 服务账号添加 namespace 内的发现、扩缩容和选主权限。模型和 Redis 等依赖按运行入口的实际配置提供目标端点。

```powershell
@"
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: trial-hermes-runtime-scheduler
  namespace: $targetNs
rules:
  - apiGroups: [""]
    resources: ["pods", "endpoints"]
    verbs: ["get", "list", "watch"]
  - apiGroups: [""]
    resources: ["services"]
    resourceNames: ["clawmanager-frontend"]
    verbs: ["get"]
  - apiGroups: ["apps"]
    resources: ["deployments"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["apps"]
    resources: ["deployments/scale"]
    resourceNames: ["$poolName"]
    verbs: ["get", "update", "patch"]
  - apiGroups: ["coordination.k8s.io"]
    resources: ["leases"]
    verbs: ["get", "create", "update", "patch"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: trial-hermes-runtime-scheduler
  namespace: $targetNs
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: trial-hermes-runtime-scheduler
subjects:
  - kind: ServiceAccount
    name: $($target.service_account)
    namespace: $targetNs
"@ | kubectl --context $targetContext -n $targetNs apply -f -
```

#### 配置目标 CM 的运行池凭据

先给目标 CM 配置 Agent 凭据和 Hermes Web 控制入口，让运行池发布后能完成上报。此时保持调度关闭。保留 5.6 的 `RUNTIME_WORKSPACE_ROOT` 和恢复业务库配置。

```powershell
$runtimeEnv = @(
    @{ name = 'RUNTIME_NAMESPACE'; value = $targetNs; valueFrom = $null }
    @{ name = 'RUNTIME_WORKSPACE_PVC_CLAIM'; value = $poolWorkspace; valueFrom = $null }
    @{ name = 'RUNTIME_SCHEDULER_ENABLED'; value = 'false'; valueFrom = $null }
    @{ name = 'HERMES_RUNTIME_IMAGE'; value = $poolImage; valueFrom = $null }
    @{ name = 'CLAWMANAGER_CONTROL_UI_ORIGIN'; value = $poolCmUrl; valueFrom = $null }
    @{ name = 'CLAWMANAGER_LLM_GATEWAY_BASE_URL'; value = "$poolCmUrl/api/v1/gateway/llm"; valueFrom = $null }
    @{
        name = 'PLATFORM_REDIS_URL'
        value = $null
        valueFrom = @{ secretKeyRef = @{ name = $poolRedisSecret; key = $poolRedisKey } }
    }
    @{
        name = 'RUNTIME_AGENT_CONTROL_TOKEN'
        value = $null
        valueFrom = @{ secretKeyRef = @{ name = $poolSecret; key = 'runtime-agent-control-token' } }
    }
    @{
        name = 'RUNTIME_AGENT_REPORT_TOKEN'
        value = $null
        valueFrom = @{ secretKeyRef = @{ name = $poolSecret; key = 'runtime-agent-report-token' } }
    }
)
$runtimeContainer = @{ name = $targetContainer; env = $runtimeEnv }
$runtimePatch = @{ spec = @{ template = @{ spec = @{ containers = @($runtimeContainer) } } } }
$runtimePatchFile = '.\trial-target-hermes-scheduler.json'
$runtimePatch | ConvertTo-Json -Depth 16 | Set-Content -LiteralPath $runtimePatchFile -Encoding ascii

kubectl --context $targetContext -n $targetNs patch deployment $targetDeploy `
  --type=strategic --patch-file $runtimePatchFile
kubectl --context $targetContext -n $targetNs rollout status "deployment/$targetDeploy"
```

#### 发布目标 Hermes Lite 运行池

要验收 Hermes 聊天页，运行池镜像需与目标 CM 的 Hermes Desktop Web 契约兼容。当前分支固定 Hermes `v0.22.5` 及其源码提交，实际要求以 [CM 的版本锁](../hermes-desktop-web/upstream.lock.json) 为准。用目标环境已验收的 digest，并核对 Agent 上报的 `hermes_desktop_web` 能力、版本、源码提交和 RPC 协议。池 Pod Ready、实例 Running 和聊天页可用分别检查。 [运行 Agent 契约](clawmanager-agent-v2-contract.md)

从旧版 Hermes 恢复到新版时，源端用兼容源版本的采集镜像取得会话数据。目标端先准备空的 Hermes 工作区，用与目标 CM 配对的 Hermes 镜像运行 5.4 的恢复适配器，由新版原生接口导入会话。核对数量、顺序和独立读回后，在同一目标工作区启动新版运行池。保留原工作区以便核对和回退。旧版的 `state.db` 无需用新版池原地打开。

下列命令从仓库标准清单提取 **hermes-runtime** Deployment，复用其 Agent、网关端口和 Pod 身份配置。生成的文件仅包含该 Deployment，并替换镜像、回连、工作区与 Secret 引用。 [Hermes Lite 标准部署清单](../deployments/k8s/cluster/clawmanager.yaml)

```powershell
$standard = Get-Content -Raw -LiteralPath .\deployments\k8s\cluster\clawmanager.yaml
$poolTemplates = @($standard -split '(?m)^---[ \t]*\r?$' | Where-Object {
    $_ -match '(?m)^kind: Deployment\r?$' -and
    $_ -match '(?m)^metadata:\r?\n  name: hermes-runtime\r?$'
})
if ($poolTemplates.Count -ne 1) { throw '未找到唯一的标准 Hermes Deployment' }

$poolJson = $poolTemplates[0] |
    kubectl --context $targetContext create --dry-run=client --validate=false -f - -o json
if ($LASTEXITCODE -ne 0 -or -not $poolJson) { throw '解析标准 Hermes Deployment 失败' }

$poolSpec = $poolJson | Out-String | ConvertFrom-Json
$poolSpec.metadata.namespace = $targetNs
$poolPod = $poolSpec.spec.template.spec
$poolContainer = $poolPod.containers | Where-Object name -eq 'runtime'
$poolContainer.image = $poolImage
($poolPod.volumes | Where-Object name -eq 'workspaces').persistentVolumeClaim.claimName = $poolWorkspace
($poolContainer.volumeMounts | Where-Object name -eq 'workspaces').mountPath = $poolWorkspaceRoot

$poolEnv = @{
    CLAWMANAGER_BACKEND_URL = $poolCmUrl
    CLAWMANAGER_CONTROL_UI_ORIGIN = $poolCmUrl
    CLAWMANAGER_TRUSTED_PROXY_CIDRS = $poolProxyCidrs
    CLAWMANAGER_RUNTIME_IMAGE_REF = $poolImage
    RUNTIME_WORKSPACE_ROOT = $poolWorkspaceRoot
}
foreach ($entry in $poolContainer.env) {
    if ($poolEnv.ContainsKey($entry.name)) { $entry.value = $poolEnv[$entry.name] }
    if ($entry.valueFrom.secretKeyRef) { $entry.valueFrom.secretKeyRef.name = $poolSecret }
}

$poolManifest = '.\trial-target-hermes-pool.json'
$poolSpec | ConvertTo-Json -Depth 32 | Set-Content -LiteralPath $poolManifest -Encoding ascii
kubectl --context $targetContext -n $targetNs apply --dry-run=server -f $poolManifest
if ($LASTEXITCODE -ne 0) { throw '目标运行池清单预检失败' }
kubectl --context $targetContext -n $targetNs apply -f $poolManifest
kubectl --context $targetContext -n $targetNs rollout status "deployment/$poolName"
```

#### 启用目标调度并验证实例

运行池 Pod 和目标 CM 均就绪后，为目标运行入口启用调度。直接管理 Deployment 时执行以下命令：

```powershell
kubectl --context $targetContext -n $targetNs set env "deployment/$targetDeploy" `
  --containers=$targetContainer RUNTIME_SCHEDULER_ENABLED=true
kubectl --context $targetContext -n $targetNs rollout status "deployment/$targetDeploy"
kubectl --context $targetContext -n $targetNs get pods -l 'clawmanager.io/runtime-type=hermes'
```

在 CM 的运行池页面确认目标 Hermes Pod 已上报且可调度。用恢复后的账号对一个 Hermes Lite 实例点一次 **启动**，等实例 Running、网关可用，再打开原会话和文件。若状态提示模型配置缺失，先在目标配置可用的模型路由，再启动验证。记录实例 ID、启动状态、会话读回和文件校验结果。

### 5.8 登记 Hermes Pro 会话和工作区

以源账号 ID `7`、实例 ID `13` 为例，源端在 `hermes_history` 中登记该实例、兼容安装版本的固定镜像及运行 UID，并新增 `pro_source_claim` 填写实例原 PVC 名称。将原卷制作成独立快照卷，源端 `workspace_claim` 指向该快照卷。快照卷根目录对应实例的 `/config`，包含 `.hermes` 和拟备份的文件目录。要在页面选取 `/config/workspace` 下的文件，在 `workspace_files` 中登记同一账号、同一实例及 `relative_root: home/workspace`。

登记的会话工作进程镜像需要兼容源和目标的会话库结构，并提供 Hermes 原生会话导出、导入和父会话查询接口。桌面按归档中的实例镜像配置启动。备份前另外核对源实例的镜像记录，确认它指向支持桌面入口且已验证可读取会话库的 Hermes Pro 镜像摘要。

目标端使用账号的隔离实例 namespace，例如 `cm-drill-hermes-pro-user-7`。在此处部署恢复管理端并提供空的专属 PVC。目标 `workspace_claim` 指向该卷，`workspace_storage_class` 与 `instance_storage_class` 一致。恢复前在卷根创建空的 `.hermes`，并按登记的 UID 和 Pod 卷组设置权限。需要恢复的文件目录由恢复任务创建；管理进程需要能按归档中的 UID、GID 和文件模式写入该卷。

在 5.4 生成目标补丁前，先写入目标 Hermes 恢复脚本的 ConfigMap。

```powershell
py -3 -B $targetRegister --config $targetConfig --side target hermes-target-script |
  kubectl --context $targetContext -n $targetNs apply -f -
```

按第 4 节选择会话和目录，再按 5.5 导入和恢复。恢复任务把目标 PVC 绑定到归档中的对应 Pro 实例。若继续按 5.6 启动实例，部署的 Kubernetes 命名空间前缀和 `RUNTIME_NAMESPACE` 使用例中的 `cm-drill-hermes-pro`，`RUNTIME_WORKSPACE_ROOT` 使用 `/run/clawmanager-trial/workspace`。目标 PVC 需允许恢复管理 Pod 与该 Pro 实例同时挂载。用 RWO 卷时，让两个 Pod 使用同一绑定节点。

### 5.9 登记 OpenCode、OpenClaw 或 DeepSeek Harness Pro 会话和工作区

在 `native_history` 中登记 `runtime`、源账号和实例 ID、会话工作进程镜像及运行 UID。`runtime` 分别填写 `opencode`、`openclaw` 或 `deepseek-harness`。`pro_source_claim` 填写该实例原 PVC 名称，`workspace_claim` 指向从原 PVC 制作的独立只读快照。`source_project_root` 和 `target_project_root` 使用实例内的绝对路径，可填写 `/config` 或其子目录。需要在页面选取 `/config/workspace` 下的内容时，在 `workspace_files` 登记相同的账号、实例和 `runtime`，填写 `relative_root: home/workspace`。

与 5.8 相同，目标恢复管理端位于账号的隔离实例 namespace，`workspace_claim` 指向该实例未来使用的空 PVC，恢复管理端与会话工作进程需要按原数据的 UID、GID 和文件权限写入。源端按 2.3、目标端按 5.4 执行 `native-history-script` 命令，使用与源和目标会话格式兼容的固定工作进程镜像。

OpenCode 会话适配器支持 1.18.13 和 2.0.27。源端与目标端的工作进程使用同一个会话库版本。备份 1.18.13 的 Git 项目时，`source_project_root` 填 Git 工作树根目录或其上级。会话和子目录在目标按相对路径恢复，并保留 Git 项目 ID。需要在目标按 Git 项目打开会话时，恢复工作区时包含对应的 Git 元数据，或在该位置放置相同的 Git 仓库。

按第 4 节选择会话和目录，再按 5.5 导入和恢复。按 5.6 启动桌面实例时，`RUNTIME_NAMESPACE` 填写隔离 namespace 去掉 `-user-<账号 ID>` 后的部分。例如 namespace 为 `cm-drill-opencode-pro-user-7` 时，填写 `cm-drill-opencode-pro`。`RUNTIME_WORKSPACE_ROOT` 使用 `/run/clawmanager-trial/workspace`。恢复管理 Pod 和 Pro 实例同时使用 RWO 卷时，将两个 Pod 调度到同一节点。

<a id="restore-acceptance"></a>
## 6. 恢复验收

1. 在目标运行入口用恢复账号登录。**恢复结果** 是只读页，可查看已恢复的资源和实例当前状态。每页实例数随可用空间调整。点击搜索图标，输入实例名称或 ID 可在全部可见实例中查找。输入页码后按回车或点 **跳转**。搜索不会缩小下载报告的范围。
2. 从 **我的实例** 打开对应实例。若实例已停止，先启动，等实例就绪后再打开原生应用或桌面。
3. 在原生应用核对会话层级、消息内容和顺序，再到工作区核对实际目录、文件和备份包含的会话附件。
4. 在 **恢复结果** 点击 **下载验收报告**。下载的 HTML 文件可离线打开，也可打印为 PDF。报告汇总恢复内容，并列出实例状态、历史会话和工作区信息。报告含实例和可见团队的名称，请按需分享。

Lite 需要相应类型的共享运行池，Pro 需要独立的桌面 Pod 和对应的恢复 PVC。容量有限时，逐个启动与验收，结束后在 ClawManager 停止本次试跑的实例。

交付包包含团队时，还需在团队页面核对成员、聊天和共享文件，等所有成员在线后验证一条新任务。 [团队恢复与验收](#teams-restore-acceptance)

| Pro 实例 | 历史会话怎么验收 |
| --- | --- |
| Hermes | 打开 Pro 桌面里的 Hermes，从历史会话列表打开恢复的对话。若镜像使用独立的本地 API，在桌面和本地 API 都就绪后复验会话。 |
| OpenClaw | 在桌面打开 OpenClaw 控制台，按备份中对应的 Agent 查找并打开会话。OpenClaw 2026.10.2 可用 `openclaw sessions --all-agents --json` 核对所有已登记 Agent 的会话。 |
| OpenCode | 在原生界面选择会话所属的项目路径，或在工作台点 **设为默认项目并重启**。父会话和子会话可能归在不同目录，分别打开并核对父子关系及消息。若打开后项目列表为空，核对恢复后的项目路径及其 Git 元数据。 |
| DeepSeek Harness | 在工作台复制恢复后的项目路径，在 DeepSeek Harness 原生界面切换到该项目，再从历史入口打开会话。若会话依赖上传附件，核对附件也能打开。 |

OpenCode 和 DeepSeek Harness 使用浏览器专用入口时，访问失败先核对目标环境的 HTTPS 入口与 Service 映射。 [专用 HTTPS 端口配置](browser-origin-ports.md)

### Pro 实例启动和历史会话排查

- **Hermes Pro 日志显示 `Hermes Lite requires runtime control and report credentials`**。核对实例在源端备份时登记的镜像与 Pro 模式是否匹配。源记录指向 Lite 时，纠正源端记录后重新备份，使用空隔离目标复验。已运行的 AgentRuntime 需要换镜像时，使用 CM 支持的升级流程和不可变 digest。 [Runtime 升级工具](../tools/runtime-upgrade/README.md)
- **Hermes Pro 桌面可连接，应用提示 `Gateway inaccessible (external_supervisor)`**。若该桌面镜像依赖 Hermes 本地网关，核对 `HERMES_GATEWAY_ENABLED` 和 `API_SERVER_ENABLED`。启用本地 API 时使用回环地址 `127.0.0.1`，以实例专用的 `API_SERVER_KEY` 认证，并由平台通过受保护的配置保存密钥。通过 CM 重启后再打开会话。
- **OpenClaw Pro 只有默认 Agent 的会话可见**。核对恢复卷中各 Agent 的原生会话库与 OpenClaw 的 Agent 配置。使用 `agents.entries` 的版本可通过原生配置工具补登备份所含的 Agent，再核对 `openclaw sessions --all-agents --json` 的结果。
- **OpenClaw Pro 容器重启，事件显示 `OOMKilled`**。核对 Pod 内存上限和隔离环境的配额，按实际峰值调整该实例资源。演练中的样本从 2 GiB 调到 4 GiB 后通过启动检查。网关若正在执行原生维护或等待上一个进程的租约过期，等它结束后再核对控制台和历史列表。
- **Pro 工作区无法读取**。检查实例是否运行、专属 PVC 是否 `Bound`，以及恢复文件的 UID/GID 与桌面进程身份是否匹配。OpenCode 原生服务报日志目录 `PermissionDenied` 时，先核对日志、缓存和状态目录的写权限，再复验会话读回。

排障时，在登记的实例 namespace 按实例 ID 查找工作负载。以下 PowerShell 命令接续 5.1 的 `$targetContext`。

```powershell
$instanceNs = '<登记的 Pro 实例 namespace>'
$instanceId = '<恢复结果中的实例 ID>'
kubectl --context $targetContext -n $instanceNs get pods -l "instance-id=$instanceId" -o wide
kubectl --context $targetContext -n $instanceNs get pvc
```

Pod 未就绪时，查看该 Pod 的事件、容器最后一次退出原因和应用日志。保留备份 ID、实例 ID 和出错阶段，便于对照恢复结果。

## 常见问题

| 现象 | 怎么处理 |
| --- | --- |
| 备份或恢复按钮不可用 | 检查当前端的就绪和准备任务状态，按缺项联系平台管理员。 |
| 找不到某场会话或某个目录 | 检查是否选择了对应实例，再核对平台登记的可采集范围和该内容在源端是否可读。 |
| 导入提示交付包无效或源和目标不匹配 | 按 5.5 核对交付包的目标登记，必要时从源端为当前目标重新导出。 |
| 启动时报 `no active models are configured` | 按 5.7 在目标端启用一个实例归属账号可用的聊天模型，然后重新点击启动。 |
| 导入后摘要不一致 | 核对源端下载的原始包、目标登记和备份 ID。用原始交付包重新预检。 |
| 目标已有业务数据 | 由平台准备新的空隔离目标，确认好环境后再恢复。 |
| 切换到隔离运行后要再做一轮导入 | 由平台准备可登录的目标管理入口和新的空恢复库，核对交付包与目标的登记匹配后再导入。 |
| 恢复后进入 **恢复结果** | 在 **我的实例** 中打开对应实例。按[恢复验收](#restore-acceptance)检查原生应用中的历史与文件。 |
| Hermes 页面从父会话入口打开续会话 | 这是 Hermes 的会话展示方式。选定续会话的内容可在该入口核对。 |
| 需要复验或提报故障 | 保留备份 ID、任务 ID、摘要和配置检查报告。通过独立渠道交接测试账号凭据或密钥。 |
