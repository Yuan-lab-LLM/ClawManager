# ClawManager 备份试行版使用手册

## 开始前

源端和目标端均从管理员导航进入 **备份**（`/admin/backups/records`）。可先[独立开通备份](#没有恢复环境时先开通备份)，到恢复时再准备独立的目标 namespace。若源和目标位于不同集群，页面交付步骤相同。

源端保存要备份的账号、实例和团队内容。目标端需要一个可登录的管理入口和一个已准备的空恢复业务库。恢复完成后，可在目标运行入口用恢复的账号登录，启动实例和团队。

环境已准备时，从[源端页面操作](#prepare-source-backup)开始。创建备份时可用默认的 **全部可备份内容**，也可切换到 **自选备份内容**。下载交付包并在[目标管理入口导入](#import-backup-package)，最后用恢复后的账号完成[实例验收](#restore-acceptance)。

### 没有恢复环境时先开通备份

源端可以独立生成备份并启用 Lite 整站定时任务。选择此模式后，恢复时再确定集群和命名空间。已绑定目标的旧包仍走原来的双端流程，不要改写其交接单或切换既有归档目录的模式。

按第 1 节先将现有 CM 升级到包含备份功能的版本。准备归档卷、准备任务专用数据库凭据和 CA。直接管理 Deployment 的集群可以按以下流程首次安装。Helm 或 GitOps 管理的部署按第 2 节分步生成清单，纳入原发布流程。

1. 管理员进入 **备份 → 首次接入备份**。页面识别当前数据库、服务器 UUID 和迁移目录摘要。确认集群标识和命名空间，填入归档 PVC、数据库管理员 Secret 和 CA ConfigMap 的名称。只填引用，不填密码。
2. 需要 Lite 整站定时备份时，分别填写手动备份的快照卷和定时备份的实时工作区卷，见[定时备份](#定时备份)。只备份数据库时可取消工作区选项。计划使用异地存储时勾选对应选项并填入已批准的 HTTPS 主机名和可选端口。暂时没有异地存储可留空。
3. 点击 **下载接入文件**，将 `source-setup.json` 交给集群管理员。管理员在仓库根目录使用有权限的 kubectl 上下文，设置下方三个变量为实际值。CM 镜像需按 digest 固定，Pod 需有明确的服务账号和 fsGroup。

```powershell
$site = @('--context', $trialContext, '--deployment', $trialDeploy, '--container', $trialContainer)
py -3 -B .\scripts\system-backup-trial-register.py --config .\source-setup.json --side source bootstrap-source @site --registration-out .\source-registration.json
if ($LASTEXITCODE -ne 0) { throw '源端预检失败' }
```

脚本读取 Deployment 和已绑定卷的实际信息，在 Kubernetes 服务端试运行，成功后新建完整登记文件，不覆盖旧文件。自动生成的 Secret、ConfigMap、准备任务及权限资源都按 Deployment 命名。同一命名空间内的不同 CM 应分别使用独立的服务账号和归档卷。若 CM 已用 `kubernetes.io/hostname` 指定节点，准备任务也会选择该节点以共享单节点卷。部署名或节点选择发生变化时，请重新生成登记文件。核对生成文件中的源端身份、数据库、镜像、存储、准备任务账号及可选异地地址。若需团队、Skill Hub 等额外范围，可按第 2.1、2.2 节补充配置。也可以从[仅备份登记模板](../deployments/k8s/system-backup-trial-source.example.json)手工填写完整登记文件。保留 `deferred_target: true` 并省略目标字段。暂不支持需要预先登记目标目录的逐实例适配器。

```powershell
$install = @('--config', '.\source-registration.json', '--side', 'source', 'bootstrap-source') + $site
py -3 -B .\scripts\system-backup-trial-register.py @install
if ($LASTEXITCODE -ne 0) { throw '登记文件预检失败' }
# 核对无误后安装并启动一次数据库准备任务
py -3 -B .\scripts\system-backup-trial-register.py @install --apply --prepare
```

安装会创建专用 Secret、服务账号、权限和挂起的准备任务，按任务 UID 生成配置，更新 CM 并等待滚动完成。`--prepare` 会再次核对任务身份和配置后启动任务并等待完成。若希望稍后启动，只传 `--apply`，再按第 3 节点击 **准备备份环境**。准备任务完成后，Kubernetes 将新密钥和只读账号同步到 CM 可能还需要一段时间。回到页面点击 **检查接入状态**，确认就绪并创建第一份备份。脚本不会创建数据库或更改备份计划。遇到资源重名、滚动失败或等待超时时，先检查实际状态，从第 2.3 节相应步骤继续，勿直接删除既有密钥。

#### 防止源端丢失

- 在源端之外保存原始登记文件和 **环境配置 → 下载 → 配置摘要**。前者供以后登记恢复端，后者可用于离线导出。两者仅包含资源引用，不含密钥值。
- 将 `source.key_secret` 的 `key` 通过独立密钥管理渠道托管，验证可取回。密钥丢失将无法解密备份。不要把密钥与交付包一起存放。
- 下载交付包或将完整归档卷定期复制到独立存储。每个备份 ID 的 `.receipt`、`.trial` 和 Lite 的 `.lite` 必须来自同一次完成的备份。默认只写本地归档卷。需要自动保存异地副本时，按下方步骤接入。保留独立副本并验证恢复后再启用自动清理。

#### 加密保管恢复密钥

源端完成准备后，在有读取登记 ConfigMap 和指定密钥 Secret 权限的受控终端执行。使用安装了 `cryptography` 的 Python 3 环境。将文件放在源集群之外的独立受控存储，按提示输入至少 16 个字符的保管口令。口令交给独立的密码管理系统。密钥和口令无需经过业务页面。

```powershell
$register = '.\scripts\system-backup-trial-register.py'
py -3 -B $register --config .\source-registration.json --side source export-kit --context $trialContext --out .\recovery.cmkit
if ($LASTEXITCODE -ne 0) { throw '恢复包导出失败' }
py -3 -B $register --config .\recovery.cmkit --side source verify-kit
```

导出会比对现场登记和准备任务留下的密钥摘要，独占创建加密文件并读回。恢复包包含源端登记和归档密钥，不包含数据库密码、对象存储账号或备份数据。离线核验可检查口令和文件完整性，实际可恢复性仍需演练。源端登记或密钥变化后，另存一份并核验，保留历史备份对应的旧包。更换托管口令使用下列命令，旧文件仍可由原口令打开。

```powershell
py -3 -B $register --config .\recovery.cmkit --side source rewrap-kit --out .\recovery-new.cmkit
py -3 -B $register --config .\recovery-new.cmkit --side source verify-kit
```

#### 源端丢失后接入全新恢复端

适用范围为最初按 `deferred_target: true` 开通的数据库及 Lite 整站备份。已经绑定固定恢复端的旧包仍须按原登记恢复，不会自动更改其身份。

1. 在 `cm-drill-` 开头的独立命名空间安装含恢复功能且镜像摘要固定的 CM，配置专用 ServiceAccount 和 Pod fsGroup。准备与源端 UUID 不同的 MySQL、独立的空业务库（名称以 `cm_drill_trial_` 开头）、管理凭据 Secret、CA ConfigMap 和已绑定的空导入卷。CM 管理库与待恢复业务库分开。Lite 还需兼容实例存储类的空工作区卷，能按原属主和权限还原文件。按备份范围准备 Skill Hub 卷、团队 Redis 及相关命名空间。
2. 在新 CM 的 **备份 → 从备份恢复** 确认目标环境信息。若业务库与当前管理库分属不同的 MySQL 服务器，填入业务库所在服务器的 UUID。勾选异地存储时填写允许访问的 HTTPS 主机及端口。确认隔离条件，下载 `target-setup.json`。
3. 在可访问新集群的管理终端还原登记。首次预检只读取目标端，将部署补丁和资源交给 Kubernetes 做服务端试运行。新文件 `target-registration.json` 不含密钥值。

```powershell
$register = '.\scripts\system-backup-trial-register.py'
$target = @('--context', $targetContext, '--deployment', $targetDeploy, '--container', $targetContainer, '--kit', '.\recovery.cmkit')
py -3 -B $register --config .\target-setup.json --side target bootstrap-target @target --registration-out .\target-registration.json
if ($LASTEXITCODE -ne 0) { throw '恢复端预检失败' }
```

4. 核对生成的登记文件，尤其是源端身份、目标 Deployment、业务库、凭据引用和独立卷。下列命令创建首次接入资源、把密钥通过标准输入写入新建的目标 Secret、绑定准备任务 UID、安装上传接收器并等待准备完成。禁止对已有恢复端重复安装。若中途失败，先检查已创建的资源并按第 5 节分步处理，请勿清空密钥或卷。

```powershell
py -3 -B $register --config .\target-registration.json --side target bootstrap-target @target --apply --prepare
if ($LASTEXITCODE -ne 0) { throw '恢复端安装或准备未完成' }
```

5. 回到目标 CM 检查接入状态。配置只读存储账号后选择 **导入并预检**，也可上传交付包。核对预检结果后再确认恢复。启动业务入口和运行池仍须满足第 5 节的隔离、权限和运行环境要求。

#### 异地保留策略和异常通知

- 在备份端 **异地存储 → 异地保留策略** 设置保留份数和最少天数。默认保留最近 7 份完整定时副本，至少 30 天，自动清理关闭。预览只列出本批候选，不会删除。仅已验证、超出两项保护范围、没有锁定且本地归档已删除的定时副本可进入清理。手动备份不参与。保留份数以同一目标的完整定时副本计算。每小时最多处理 10 个指定对象版本，删除不可撤销。清理前复核受保护版本仍可访问。配置或候选变动后需要重新预览再启用。
- 自动清理需要独立账号，仅允许在源端目录执行 `s3:DeleteObjectVersion`。为 `source.prepare.cleanup_secret` 指定独立 Secret 名，`config.json` 使用下方存储连接格式，同桶、区域和地址，使用与写入账号不同的密钥。未配置独立清理账号时可保存规则和预览。恢复端永远不需要删除权限。
- **开启备份异常桌面提醒** 仅在浏览器授权且当前备份页面打开时有效。后台通知可在源或目标的 `prepare.alert_webhook_secret` 指定专用 Secret 名。其 `config.json` 形如 `{"url":"https://alerts.example.org/cm","token":"<专用令牌>"}`。令牌可省略。管理员自行维护收件服务，使用受信任的 HTTPS，禁止重定向。CM 每分钟检查状态，用 POST 发送 `event`（`alert` 或 `recovered`）、`site`（命名空间）、`side` 和 `issues`。接收服务应返回 2xx。异常包括备份失败、计划跳过、异地复制或清理异常、归档异常、缺少近期备份、低容量、恢复异常和监测不可用。相同异常在同一监控进程内去重，失败后下一轮按最新状态重试。多副本或进程重启时接收方也应去重。
- 两个可选 Secret 都应在安装前创建，分别指定到登记文件的 `prepare` 字段。既有部署可按发布流程把文件只读挂载到 CM 容器，分别以 `SYSTEM_BACKUP_TRIAL_OFFSITE_CLEANUP_CONFIG_FILE`、`SYSTEM_BACKUP_TRIAL_ALERT_WEBHOOK_FILE` 指定绝对路径。不要把凭据内容放进登记文件、前端或日志。

#### 可选 · 自动将新交付包复制到独立对象存储

1. 在源集群之外准备支持 HTTPS、对象版本管理和按版本读取的 S3 兼容桶（如 MinIO）。启用版本管理，并核对源端 CM 信任的 CA。为 CM 单独创建账号，只允许查询桶版本管理状态、在 `clawmanager/` 前缀写入、按版本读取和中止未完成的分段上传。不要授予删除对象或版本的权限。独立设置桶保留期，避免生命周期规则提前清除副本。
2. 为备份端选择一种接入方式。手动上传交付包时，恢复端无需对象存储账号。

**页面管理**。首次接入时指定异地地址，完整登记文件将包含 `source.offsite_endpoint` 和 `source.offsite_secret`。安装会为 CM 专用服务账号授予对该 Secret 的 get 和 patch 权限。初始状态仅保存本地备份。通过 HTTPS 打开 **备份 → 异地存储 → 配置异地存储**，输入桶、区域和访问密钥。点击 **测试连接** 不会保存配置。点击 **验证并启用** 会重新检查桶版本管理，写入小型测试文件并按版本读回，校验通过才保存。测试文件位于 `clawmanager/<源端位置摘要>/connection-test.txt`，多次验证会保留多个版本，可对该文件单独设置生命周期。启用后可 **更换访问密钥**，地址、桶和区域保持固定。其他管理员已更新配置时，重新读取后再操作。

**外部管理**。在源端命名空间通过密钥管理工具准备专用 Secret，例如 `backup-offsite`。其中的 `config.json` 使用以下格式，端点填写主机名和可选端口。不要将实际凭据写入登记文件、Git 或命令行参数。

```json
{
  "endpoint": "storage.example.org:9000",
  "region": "us-east-1",
  "bucket": "cm-site-backups",
  "access_key": "<专用访问标识>",
  "secret_key": "<专用访问密钥>"
}
```

外部管理方式只在登记文件的 `source` 内增加 `"offsite_secret": "backup-offsite"`。首次安装沿用上面的 `bootstrap-source`。预检检查 Secret 存在，可在页面测试连接，凭据仍由外部管理。已接入系统按原发布流程更新配置摘要和应用挂载，重新确认受配置变更影响的定时计划和保留策略。
**确认异地副本**。创建一份测试备份，在 **备份与恢复记录** 确认 **异地副本校验通过**。仅新建且本地读回通过的手动和定时备份进入复制队列，旧记录不会自动上传。对象名为 `clawmanager/<源端位置摘要>/<备份 ID>.tar`。从独立存储按备份 ID 和记录中的版本下载，核对交付包 SHA-256，再用原导入流程演练。即使源端不可用，也可以按对象名和版本时间查找。请独立保留登记文件和密钥。

**从恢复端直接导入（可选）**。恢复端可以等到需要恢复时再部署。使用独立保存的源端登记信息和解密密钥，准备与交付包匹配的恢复环境。无需连接原 CM。为 `target.prepare` 同时设置 `recovery_endpoint`（HTTPS 主机名及可选端口，不带协议或路径）与 `recovery_secret`（恢复端专用 Secret 名），CM 使用独立服务账号并信任存储证书。登记脚本会生成凭据占位和限定到该 Secret 的授权。两项均省略时仍可手动导入。

在恢复端 **异地备份 → 配置异地存储** 填写桶、区域和独立只读账号。将 `s3:ListBucketVersions` 限制到桶内 `clawmanager/<源端位置摘要>/` 前缀，仅授予该目录对象的 `s3:GetObjectVersion`。空目录只能验证列举权限。按上传时间和备份 ID 选择版本，点击 **导入并预检**。列表仅表示存在交付包，预检通过后需另行确认恢复。存储应与源端位于不同故障域。

本地任务成功只表示本地备份完成。后台按版本完整读回并核对交付包摘要，失败后约 5 分钟重试，进程异常退出时正在复制的任务最多等待约 31 分钟再重新领取。复制失败或长时间未完成会在管理概览提醒。请检查存储访问、版本管理、凭据和本地剩余空间。未校验通过的副本会阻止对应本地文件被手动删除或自动清理。清理已校验的归档时，CM 还会检查远端对应版本是否存在且大小一致，不会删除远端对象。轮换凭据请保留原端点、区域、桶及 Secret 名称。

#### 源端 CM 已不可用时

有完整的交付包可直接进入目标登记步骤。只有归档卷副本时，在同版本 CM 镜像内将归档目录只读挂载，将源端配置摘要挂载为文件，输出目录使用独立可写卷。根据 `.receipt` 文件名选择备份 ID。命令检查归档摘要并生成交付包，不连接原 CM、原数据库或 Kubernetes，也不读取密钥。输出文件必须不存在。

```sh
export SYSTEM_BACKUP_TRIAL_ENVIRONMENT_PROFILE_FILE=/config/environment.json
export SYSTEM_BACKUP_TRIAL_READ_DIR=/archive
/usr/local/bin/system-backup-trial-import export-deferred "$BACKUP_ID" "/export/$BACKUP_ID.tar"
```

复制原始仅备份登记文件，保持 `deferred_target: true` 和源端身份不变。参照[双端模板](../deployments/k8s/system-backup-trial-registration.example.json)补齐实际 `target`，核实隔离后设置 `target_isolation_confirmed: true`。Lite 整站还需登记目标共享卷、运行入口及所选内容需要的目标资源。只执行第 5 节的目标端步骤。即使使用同一集群，也需在目标准备任务启动前从独立渠道提供原密钥。完成导入和预检后再执行恢复。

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
| `migration_catalog_sha256` | 与 CM 服务同一版本的 `system-backup-migrate -catalog-only` 输出中的 `sha256`。 |
| `source.cluster`、`source.namespace` | 当前集群标识和现有的源 namespace。 |
| `source.image`、`source.service_account` | CM 容器的完整 digest 镜像引用和现有 CM Pod 的服务账号。 |
| `source.artifact_claim`、`source.artifact_storage_class` | 源端专用归档 PVC 名和实际 StorageClass。 |
| `source.key_secret`、`source.source_read_secret` | 准备 Job 将写入的备份密钥和备份专用只读账号所用的两个独立 Secret 名。 |
| `source.prepare` | 实际业务库名、MySQL UUID、MySQL 账号允许的连接来源 `account_host`、准备 Job 名和版本、Job 专用服务账号、环境 ConfigMap 名、DSN Secret、CA ConfigMap，以及卷权限所用的 UID 和 GID。 |
| `target`、`target_isolation_confirmed` | 按模板填预先选定的隔离目标，核实隔离后将 `target_isolation_confirmed` 设为 `true`。同一集群使用相同的集群标识和不同的 namespace。目标 namespace 以 `cm-drill-` 开头，恢复业务库以 `cm_drill_trial_` 开头，目标使用独立的 MySQL 实例，`server_uuid` 与源端不同。 |

预先绑定恢复目标时需填好 `target`。仅备份模式无需填写目标端。本节命令只部署源端的准备任务和应用配置。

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

### 备份概览

在源端的备份页面顶部，可以查看当前归档位置的全部备份统计，翻页不会改变统计范围。概览每 30 秒更新一次，切回页面或恢复网络连接时也会重新读取。

- **当前保留备份** 按成功记录统计，分为定时和手动两类。已删除或正在删除的归档不计入，校验不符或无法读取的归档会单独提示。点击 **已锁定** 可查看受保护的备份。
- **最近备份成功时间** 按北京时间显示。**近 7 天成功率** 按过去 168 小时内结束的成功和失败任务计算，包括后来已清理归档的任务。正在执行的任务和恢复任务不参与计算。没有已结束的备份任务时显示“—”。点击失败次数可查看对应记录。
- **复检通过 / 当前保留** 只统计后续校验通过的归档。创建备份时的首次读回不计作复检。概览读取已记录的结果，打开页面不会触发文件校验。
- 当没有保留备份、近 7 天没有成功备份或归档出现异常时，页面会提示风险。点击 **查看异常归档** 可检查校验不符、无法读取或删除未完成的记录。在记录区点击 **查看全部记录** 可取消筛选。

### 管理首页的备份与恢复提醒

管理首页只显示当前环境的提醒。在恢复端，最近一次恢复或清空恢复数据失败、状态待确认时，点 **查看恢复记录** 进入恢复管理页，再点顶部的 **查看相关记录**。页面会清除旧的搜索条件并切换到对应记录。后续恢复或清空成功后，提醒自动解除，旧记录仍可查询。

在备份端，最近一次备份状态待确认时，点概览里的 **最近一次备份状态待确认，查看记录**。失败提醒可查看全部失败记录，近 7 天失败次数仍只统计这段时间内结束的任务。发现归档校验不符、无法读取或删除未完成时，点 **查看异常归档**。查看记录不会触发备份、恢复或清空操作。

已登记的源端出现下列情况时，管理员会在 **控制台** 顶部看到提醒。点 **查看备份** 可进入备份页，检查任务记录、定时计划或存储策略。

- **最近一次备份失败** 表示最近结束的备份失败。**上次定时备份未执行** 表示已记录一次跳过，例如错过执行时间或当时有其他任务。两项都在后续备份成功后解除。跳过不计入任务失败次数。
- **近 7 天没有成功备份** 采用与概览相同的 168 小时窗口。如果从未成功，或成功归档已全部清理，提醒会直接说明当前情况。
- **备份存储** 使用率达到预警线时显示实际用量和阈值，低于预警线后解除。Lite 整站使用已保存的保留策略预警线，未设置时按 80% 预警。无法读取用量或策略时会单独提示。提醒不会触发清理。

控制台在前台每 30 秒检查一次，切回页面或网络重连时重新检查。同步失败时会提示并保留上次读取的提醒。后台服务每分钟独立检查一次，状态变化时写入服务日志。提醒仅在站内显示，不向外部发送消息。

### 定时备份

在已登记的 Lite 整站源端，管理员可打开 **定时备份**，选择每天或每周的某一天，按北京时间设置执行时间，然后点 **启用计划**。每个源端归档位置保存一份计划，默认关闭。页面显示下次执行时间和上次结果。**暂停计划** 只停止后续调度，已经领取的任务会继续执行。

- 定时任务采用 **全部可备份内容** 的 Lite 整站范围，不包含 Pro 实例。请在计划时间前停止相关 Lite 实例和团队，并核对归档空间。每次执行和重试都会从只读挂载的实时工作区重新采集文件，逐项复核实例目录和团队共享文件，并再次核对数据库记录及停写状态。采集期间请保持停写，直到任务完成。默认保留历史归档，启用自动清理后按所选策略执行。
- **无法读取实时工作区** 表示未登记来源、原卷身份不符或只读挂载不可用。此时已有计划可暂停，到点执行会失败，不会回退到预制快照。普通手动备份继续使用登记快照。旧版定时任务使用的预制快照可能早于任务时间。
- 平台管理员需在登记文件的 `source` 中填写 `schedule_workspace_claim` 和 `schedule_workspace_uid`，分别为源命名空间中实时工作区 PVC 的名称和 `metadata.uid`。卷应包含实际使用的 `<运行时>/user-<用户 ID>/instance-<实例 ID>` 和 `teams/user-<用户 ID>/team-<团队 ID>-shared`，须与手动快照卷、归档卷分开。仅支持已核实来源且使用此统一目录布局的实时卷。不能把旧副本当作实时来源。登记工具生成仅允许读取指定 PVC 的权限及 `/var/run/clawmanager-trial/schedule-source` 只读挂载。更新登记与源端部署后，重新确认计划。采集直接写入加密备份，不创建额外的存储快照，不自动停止业务。
- 到点后再次核对管理员权限、环境登记和源端就绪状态。执行期间如有其他备份任务占用，会跳过本次。服务恢复后仅补执行迟到不足 15 分钟的任务。旧计划的登记信息变化时，请重新核对并保存。创建或最后保存计划的管理员权限失效时，计划会暂停。
- 在 **备份与恢复记录** 中查看标为 **定时备份** 的任务。若结果为“待确认”，请先检查任务和归档，系统不会自动重跑同一时段。
- 定时计划由管理库迁移 127 创建，备份包不携带计划。部署新准备任务前核对迁移目录摘要。恢复端不执行备份计划。

### 备份存储和保留策略

在 Lite 整站源端的 **备份存储** 查看归档卷可用空间。**备份文件占用** 汇总当前归档目录中备份密文、工作区密文和校验文件的逻辑大小，包含已锁定和删除未完成的留存文件。没有当前历史记录的旧归档也会计入占用，但不会被保留策略清理。目录无法完整读取时显示“未知”。使用率按卷总量减去当前进程可用空间计算，包括卷内其他文件及文件系统预留空间。页面每 30 秒更新，窗口重新聚焦或网络恢复后也会检查。展开 **保留策略** 时保留当前编辑内容。无法读到卷容量时显示不可用。

- **使用率预警线** 默认为 80%，可设为 1% 至 100%。达到预警线时页面显示提醒。预警不会直接删除文件。卷快满时请在下次执行前清理或扩容。
- **适用范围** 默认为「仅定时备份」，已有策略升级后沿用这一范围。「仅手动备份」包括手动重试，保留所有定时备份。「全部备份」将手动和定时备份按时间合并排序，整站和局部备份分别计数。例如设置保留 1 份时，近期的局部备份不会挤掉最近的整站备份。范围不明的旧手动 Lite 备份会跳过策略清理，也不能作为另一份整站备份的证明。切换范围会清空预览并取消表单中的自动清理勾选，保存后才会变更策略。
- **保留最近几份备份** 默认为 7，取值为 1 至 100。仅统计当前源端归档位置中已成功读回且符合所选范围的备份，排除已删除、删除未完成或已标记损坏的归档。例如，已有 1 份定时备份和 2 份手动备份，保留 1 份时，上述三个范围分别可清理 0、1、2 份。
- **最短保留天数** 默认 0，表示只按份数保留。设置 1 至 3650 天后，只有超出保留份数并且从备份完成起已满指定天数的文件才能被策略清理。每天按 24 小时计算。保留最近 1 份、最短保留 7 天时，最近 7 天内完成的备份均会保留，最近 1 份未锁定备份即使早于 7 天也会保留。此限制适用于预览清理和自动清理。要同时防止从历史记录单独删除，请锁定备份。
- **最后一份整站备份** 从历史记录单独删除整站或范围不明的 Lite 归档前，系统会读回核验另一份整站备份。找不到或无法校验通过时会阻止删除。
- **锁定备份** 在源端展开“备份与恢复记录”，选择一份成功的备份并锁定。锁定的备份可校验和下载，不能通过页面或接口删除，也不占保留份数。管理员点 **解除锁定** 并确认后，该备份重新参与清理，解锁本身不会删除文件。锁定仅在当前源端生效，不能防止在存储系统中直接删除文件。
- **预览清理** 可按尚未保存的范围、份数和天数查看清单。已锁定以及超出份数但未满最短保留天数的备份会分别提示。预计释放量为备份密文和工作区密文的合计，实际可用空间以卷统计为准。保存策略不会立即删除备份。要立即执行，请保存后重新预览，核对备份时间、方式和名称，确认已有独立副本，再点 **清理所列备份**。清单变化后需重新预览。
- **范围内备份成功后自动清理** 默认关闭。确认开启后，从下一次新启动的范围内备份成功起生效。自动和手动清理均从最早的候选备份开始，每次最多 10 份。执行前重新核验保留副本的密文和工作区，并在移除候选归档前逐份校验。清理永久删除源端文件，保留历史记录和已导入的副本。
- 下载或备份任务占用时会跳过清理。若校验或删除中断，检查上次清理结果和任务记录。已删文件不会自动恢复。最后保存策略的管理员失去权限后，自动清理会在下一次执行检查时关闭。登记变更后请核对并重新保存策略。

保留策略存储在管理库迁移 128 的专用表中，迁移 129 增加适用范围，迁移 130 增加最短保留天数，既有策略默认为 0 天。仅更新源端 CM 镜像且需沿用原定时计划时，平台可在该次发布中设置 `SYSTEM_BACKUP_TRIAL_SCHEDULE_IMAGE_TRANSITION`，值为同仓库的旧、新镜像完整摘要引用，以英文逗号分隔。仅在当前镜像等于新引用且原登记其余字段完全匹配时接受原计划。首次接入实时卷时，默认需在页面重新确认计划。若平台管理员已逐项核对新旧登记，可在发布时将 `SYSTEM_BACKUP_TRIAL_SCHEDULE_WORKSPACE_TRANSITION` 设为原计划和新登记的完整 SHA-256 指纹（按服务端 `retryFingerprint` 计算，英文逗号分隔）。仅允许首次新增卷名与 UID，镜像变化仍须单独声明，其余字段必须一致。此授权只适用于定时备份，不适用于更换实时卷、校验计划或自动清理。

首次接入由页面管理的对象存储时，默认需要管理员重新确认定时计划。平台若已核对目的地，可以在发布时设置 `SYSTEM_BACKUP_TRIAL_SCHEDULE_OFFSITE_TRANSITION`，用英文逗号依次连接去除 `offsite_secret`、`offsite_endpoint` 后的本地配置指纹和完整新配置指纹（均按 `retryFingerprint` 计算）。本地配置仍须匹配原计划，镜像和实时卷的变更各自需要独立核准。此设置不能用于切换已登记的目的地，不会开启校验或自动清理。

### 备份校验

在已登记的 Lite 整站源端打开 **备份校验**。点 **立即校验全部** 即可开始一次检查，无需先启用计划，也不会改变下次计划时间。点 **自动校验** 可按北京时间设置每天或每周的执行时间，默认关闭。暂停计划不影响已领取的校验。

- 校验范围为当前源端有成功记录且未删除的备份，包括手动、定时和已锁定的备份。跳过删除未完成的记录。目录中没有历史记录的旧文件只计入占用。校验不会删除或修复文件，也不会启动恢复。
- 系统读取归档及工作区密文并核对校验文件、文件名、大小和摘要。校验通过表示备份文件与记录一致，业务可用性仍需通过导入和恢复演练确认。
- 页面显示本次或上次批量校验的开始时间和通过、校验不符、无法读取的数量。告警区列出最近 5 份仍有异常的备份。**备份与恢复记录** 中可查看每份备份的最近校验结果。发现异常先核对卷挂载、读取权限和独立副本。修复后点 **校验归档**，复检通过会清除对应告警。单份复检不会改写上次批量统计。异常备份在复检通过前不计入保留策略。
- 建议错开备份和清理时间。定时校验遇到正在执行的备份时会在 15 分钟内重试领取，超过时间则跳过。校验中遇到任务占用可能提前结束。单次校验上限 1 小时，服务意外退出后未完成的任务最迟到时显示中断。请检查状态后再操作。
- 校验计划与结果保存在源端管理库，迁移 131 新增计划表。执行计划的管理员失去权限后会暂停计划。环境登记发生变化后需要重新核对计划。恢复端不执行校验计划。

### 操作审计

在备份页的 **备份与恢复记录** 下方展开 **操作审计**。仅当前环境的有效管理员可以查看。源端和恢复端分别保存本端的操作。新版本启用后开始记录，过去的操作仍按原有任务记录查询。

- 按 **下载**、**删除与清理**、**导入与恢复** 或 **策略变更** 筛选。时间为北京时间，每页 10 条。首页每 30 秒自动同步，翻看较早的记录时可以用 **上一页** 返回。窄屏下可在表格内横向滚动。
- 每条记录包含操作时间、操作类型、结果、管理员编号、手动或自动触发方式，以及相关编号或策略设置。自动任务显示保存该策略的管理员。策略变更记录保存后的设置，不包含密钥、下载凭证、备注正文或归档内容。
- 创建备份和恢复任务分别记录开始和最终结果。**已受理** 只代表请求已被接受。下载以服务端交付包传输结果为准，申请一次性下载凭证不计作下载，服务端无法确认浏览器是否保存到本地。
- 手动批量清理显示删除份数，每份按策略删除的备份另有独立记录。删除归档不会清除审计记录。若操作已完成但审计写入失败，服务会在日志中记录故障和必要的操作信息，不会自动重做该操作。

### 任务进度与历史记录

在 **备份与恢复记录** 中按时间倒序翻页，展开任务查看操作人、任务编号、阶段、耗时、内容计数和可用的密文摘要。Lite 整站任务会按已处理的工作区公布进度，打包时显示已处理条目和字节数。工作区写入后仍需读回校验，以最终任务状态为准。

**文件存在** 表示归档回执与文件大小通过初步检查。点 **校验归档** 会重新读取密文并核对摘要，整站包也会检查独立工作区密文，耗时与归档大小有关。可在源端点 **重新下载**，交付包使用当前登记的目标。归档不可用时先检查挂载和原始文件。重启后未能确认结束状态的任务显示 **状态待确认**，请先核实原任务和归档。历史记录不能用于跳过恢复预检或启用隔离运行。

已结束的任务可点 **编辑名称和备注**，名称最多 80 个字符，备注最多 500 个字符。其他管理员也可以查看，请勿填写密钥或凭据。确认已有独立副本后，可在源端点 **删除归档**。确认后系统核验密文并永久移除源端对应文件，保留任务记录和已导入的副本。若中途失败，检查归档卷后点 **继续删除**。

如果服务重启后没有找到对应的运行中任务，记录会显示 **状态待确认**。在备份端展开 **备份与恢复记录**，点击 **查看状态待确认的备份**。原记录保留，不能据此判断归档可用。旧记录未保存范围时，请重新选择范围并创建备份。

失败或状态待确认的备份可点 **按原范围重新备份**。系统在任务开始时加密保存选择参数，成功后移除这些参数。重试时重新检查环境和可用范围，读取当前源数据并生成新任务。登记或密钥变更后请重新选择。失败的恢复如果已有明确的备份 ID 和摘要，可点 **重新检查并准备恢复**。核对预检结果后手动执行，不会自动清空数据。

点 **检查此备份**，对照 CM 镜像、工作区存储类和备份包含的业务表数量。旧包未记录的字段及无法读取的目标数量显示为“未知”。相同数量不保证内容一致。已启用过的目标即使切回管理页也会保留业务保护，此时可导入和预检，不能直接覆盖原站。

每次更新 CM 后，重新核对迁移目录摘要和两端登记。启用隔离运行前，在恢复库执行 `SELECT filename FROM schema_migrations ORDER BY filename;`，逐项核对是否包含对应版本 `-catalog-only` 输出的全部 `filenames`。管理库和恢复库分别维护迁移记录。已配置业务入口切换的恢复端会在预检、写入和切换前检查迁移。缺少迁移或无法读取迁移记录时会阻止操作，处理后请重新检查。历史记录从本版开始写入本端管理库，按源或目标、集群、命名空间及归档卷区分。之前的交付包保留原来的导入路径。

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
| 恢复成功，但启动日志中出现 `gated application requires offline migration` | 保留已恢复的数据。管理员核对恢复库名称、服务器 UUID 和 CM 版本，用匹配的 `system-backup-migrate` 在恢复库离线补齐迁移。确认新进程就绪并核对备份 ID 后，打开 `/login?restored=1`。无需重复导入或恢复。 |
| 团队持续启动中，运行池没有收到分配 | 检查目标 namespace 内 `clawmanager-controlplane-leader` 和 `clawmanager-runtime-scheduler` 两个 Lease，确认均由当前目标 CM 持有且持续续租。旧登记缺少任一 Lease 或对应权限时，重新应用登记工具生成的目标资源。 |
| 运行池 Pod 已就绪，但 Runtime 管理页面没有已登记的池或空闲容量 | 先确认本轮恢复的业务入口已启用。仍处于恢复管理阶段时，提前启动的 Agent 会等待并重试注册。启用后，等所需类型均已登记且有空闲容量再启动实例。若持续未登记，按下文的运行池检查步骤排查。 |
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

Lite 工作区恢复需要保留目录和文件的属主。使用非特权账号时，请确认恢复进程能在目标目录创建子目录并保留源文件的 UID、GID。预检提示工作区文件异常时，先核对挂载、父目录属主和恢复进程身份。可为新恢复卷准备符合该身份的空目录，避免修改既有业务目录权限。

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

- **仅备份模式的恢复端**。无论是否同集群，一律按下方跨集群步骤提供独立保管的密钥。
- **预先绑定目标且同集群跨 namespace**。使用第 2.3 节源端登记已生成的权限。源端完成 **准备备份环境** 后，目标准备 Job 会按该权限读取源端试行密钥并写入目标 Secret。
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

**查看预检与恢复进度**

- 预检分别显示备份读回、摘要和恢复条件。通过列表或交接单选择副本时，摘要必须与选中的副本一致。直接输入备份 ID 时，页面显示已读取的摘要，请与源端核对。
- 涉及共享工作区时，预检会对比工作区备份参考大小和目标卷当前可用空间。Lite 使用归档大小，其他共享工作区使用文件总大小。数据库、独立卷和文件系统开销需另行确认。续恢复可能复用已有文件，空间提示仅供参考。
- 恢复完成前，系统会复核本次涉及的工作区文件、会话、团队工作区或 Skill Hub 文件，最后从目标数据库读回并核对记录。任一检查未通过，任务会停止并标记失败。任务、历史详情和下载的恢复记录仅展示实际执行的检查，旧记录不补填结果。
- 恢复 Lite 工作区时，系统先写入文件，再逐个复核。进度条只表示当前阶段的完成比例。进入复核阶段会重新计数，等恢复任务显示成功后再确认恢复结果。
- 若恢复请求未得到确认，请先查看当前任务和恢复记录，避免重复提交。任务状态更新失败时页面会自动重试。恢复失败后可根据阶段、实例编号和错误提示排查。

**查找和下载恢复记录**

- 在 **已导入备份** 中，点击某个副本的 **恢复记录**，可直接查看该备份的历次恢复任务。点击 **查看全部恢复记录** 清除查询条件。也可以展开 **备份与恢复记录**，按结果筛选或输入备份 ID、任务 ID 的一部分进行搜索。
- 展开成功或失败的恢复任务，点击 **下载恢复记录**，即可保存文本文件。成功记录列出业务数量，失败记录提供失败阶段和排查建议。记录描述任务完成时的情况，后续清空或重新恢复不会改写这份结果。
- **状态待确认** 表示系统没有找到与记录对应的运行中任务。请先核对目标数据及操作审计。该状态下无法下载完成记录。若原记录包含备份 ID 和校验摘要，可点击 **仅重新预检原备份**，核对当前备份和目标环境。预检不会清空数据或执行恢复，也不能证明上次恢复已经完成。

**管理已导入的备份**

- 在 **已导入备份** 中搜索备份 ID，或按完整性状态筛选。点击备份 ID 查看完整编号、大小、校验时间、密文摘要和 Lite 工作区文件信息。回执时间取自目标卷上的回执文件，可能与源端创建备份的时间不同。
- 点击 **校验** 或 **重新校验**，系统会按回执核对本地密文和随附的 Lite 工作区文件。此前导入的副本首次显示为 **待校验**。文件版本变化后需要重新校验。遇到异常时，先核对源端交付包和目标卷上的文件。
- 要使用已有副本，点击 **选择并预检**，核对预检结果后再手动发起恢复。单独校验文件不会替代恢复预检。
- **删除副本** 经确认后仅删除目标卷上该份备份的文件，保留源端备份、恢复记录和已恢复业务数据。当前恢复、已登记切换任务和历史归档关联的副本受到保护。列表显示引用该副本的归档数量。删除前会按备份 ID 再次核对，清单或任务登记异常时暂停删除。恢复端备份卷使用率达到 80% 时会提示检查剩余空间，卷已满时需先释放空间或扩容。正在执行任务、运行入口已启用、清空尚未完成或文件校验异常时，删除可能被阻止。

已登记运行入口的 Lite 整站试用目标，在恢复另一份备份前，可点击 **清空隔离恢复数据** 并确认。系统清除隔离库里已恢复的业务数据和相应工作区，保留数据库结构、恢复管理入口和已导入的备份包。如果清空中断，修复页面提示的问题，再点 **继续清空恢复数据**。清空完成后，选择备份 ID，再点 **检查此备份** 和 **恢复并启用隔离运行**。已启用隔离运行入口的目标受覆盖保护，可按下节归档并重新准备。

交付包读回成功后，**实例启动前置检查** 汇总检查结果，可以按运行时和检查原因筛选，再点实例的 **详情**。例如运行池副本数为 0、专属卷未绑定或 Pro 记录指向 Lite 镜像。结果标为 **待核对** 时，由平台确认实际运行配置。含非默认 OpenClaw Agent 会话的备份会提示核对 Agent 登记。处理启动缺项后再启动对应实例，数据恢复仍按交付包和目标卷的校验结果执行。

已有目标升级后重新应用第 5.3 节生成的登记资源，可补齐针对标准运行池 Deployment 和已登记工作区 PVC 的只读权限。自定义运行池需给目标管理账号配置对应名称的读取权限。

同集群跨 namespace 和跨集群均可导入同一种 `.tar`，导入成功后即可预检。交付包绑定导出时登记的源端和目标端。若换了目标集群、namespace 或导入卷，先在源、目标两端更新登记并核对配置，再从源端为新目标重新下载交付包。核对重新导出的备份 ID 和密文 SHA-256 与原备份一致。通过其他方式传输备份原件时，在源端展开 **单独传输备份原件** 下载交接单。将同一备份的 `.trial` 密文和 `.receipt` 回执放入目标导入卷，再在目标端展开 **已有备份原件**，点击 **选择恢复交接单** 导入 JSON。

#### 已启用的 Lite 整站如何重新准备

在已启用的目标端，用恢复后的管理员账号进入 **备份与恢复**。在 **本轮恢复** 核对备份 ID、备份中的用户数和实例数。点击 **查看恢复结果** 可在新标签页查看只读结果。

**准备下一轮恢复** 单独显示归档任务状态。未登记时不影响本轮恢复。点击 **下载登记信息**，将 `readiness.json` 交给平台管理员。下载不会暂停业务或启动归档。如果归档失败，请管理员先核对旧数据和环境状态。

准备切换时，先停止所有实例和团队，等待写入、命令和团队任务结束，点击 **重新检查**。平台已为本轮登记归档任务并且检查通过后，可点 **归档并重新准备**，核对影响后确认。切换会中断当前会话。稍后以原管理账号登录同一入口，核对空恢复库、导入卷和新一轮准备状态，再开始导入。

连接中断时先重新检查任务状态。页面无法确认任务结果时不会自动重新提交。若任务失败，平台管理员应检查旧数据、归档和新环境，再决定如何恢复服务。**恢复结果** 页保持只读。

**查看环境归档**

回到恢复管理入口后，展开 **环境归档**。清单按归档时间倒序显示，每页 5 条。卷占用是统计时 Longhorn 报告的工作区卷和技能库卷实际大小之和，包含存储开销，未乘以副本数。数据库大小按表和索引估算，单独列出。统计时间来自平台最近一次盘点。使用新版归档程序切回管理入口时，系统会自动登记新归档。未盘点的环境显示 **用量待统计**，不计入已统计卷占用。

展开 **预览归档清理** 可查看哪些环境需要保留，哪些可以进一步复核。最近一次归档、已登记切换任务的归档、缺少匹配原备份或用量待统计的归档均保留。切换登记异常时全部保留。预览汇总所有页可复核环境的卷占用和数据库估算，实际可回收空间需由平台确认。预览不会删除归档、原备份或已导入副本。

**清理单个归档**

在 **预览归档清理** 中找到可复核的旧环境。未登记任务时，点 **下载清理登记信息**，把文件交给平台管理员。下载只生成该归档的登记信息，不能启动清理。

平台登记对应的一次性任务后，展开预览，点 **清理此归档**，核对环境和归档时间，再点 **确认永久清理**。此操作将删除该归档的旧数据库、工作区卷和技能库卷。上次恢复后新增的内容将无法找回。原备份、导入副本及历史记录保留。

提交前系统重新比对任务和归档清单，并读回校验原备份。清单变化或原备份不完整时会拒绝提交。若连接中断，重新展开 **环境归档** 核对实际任务状态，系统不会自动重提。若清理失败，部分数据可能已移除，请平台管理员先核对存储卷和数据库。操作审计中的「提交归档清理」记录请求结果，完成状态以平台任务为准。

**恢复备份时的数据（先预检）** 会选中当时的备份并重新预检，仍需单独确认恢复。恢复内容以原备份为准，不含在旧环境中后续产生的变化。若显示 **未找到匹配的原备份**，请核对交付包及导入记录。归档清单和原备份是分开保留的，重新导入原包不会接管旧库、旧卷或团队会话。

**平台更新归档清单**

在使用 Longhorn 的 Lite 恢复端，平台运维人员可在归档完成、旧卷卸载后运行 `scripts/system-backup-trial-archives.py`。脚本只读取资源，要求归档 Job 和同名不可变计划 ConfigMap 仍在，环境配置以 `trial-app-profile` 卷挂载。使用能读取归档库统计的管理库连接执行脚本内的 `QUERY`，将无列名的两列结果传给脚本。示例中的变量由平台提供。

```bash
set -eo pipefail
tool=scripts/system-backup-trial-archives.py
query=$(python3 "$tool" --query)
index=$(mktemp)
trap 'rm -f "$index"' EXIT
mysql -N -B "$management_db" -e "$query" |
  python3 "$tool" "$namespace" "$deployment" "$older_job" "$latest_job" > "$index"
test -s "$index"
kubectl -n "$namespace" create configmap trial-archive-history \
  --from-file=index.json="$index" --dry-run=client -o yaml |
  kubectl -n "$namespace" apply -f -
```

每次传入所有要展示的已完成任务，最多 500 个。首次配置时将该 ConfigMap 以只读目录挂载到恢复端 CM 容器，将 `SYSTEM_BACKUP_TRIAL_ARCHIVE_INDEX_FILE` 指向目录内的 `index.json`。后续通过重新生成清单补充存储统计，等待挂载更新后重新展开。旧版归档任务仍需手工纳入清单。

新版归档程序把新增条目随 CM 模板变更写入 `SYSTEM_BACKUP_TRIAL_ARCHIVE_ADDITIONS`，并取消上一轮的切换任务绑定。发布 CM 时保留该变量。按恢复批次合并，重复归档同一批次时以较新的归档时间为准。变量上限 96 KiB，合并后最多 500 个批次。接近上限时，平台应先确认相同批次、环境、备份及摘要已纳入持久清单且统计已更新，再从变量中移除对应条目。清单中必须保留全部仍在使用的归档。不要用 `subPath` 挂载单文件。CM 无需新增集群权限。任务身份、旧卷绑定或数据库统计无法确认时，先排查原因并保留上次清单。

**平台登记一次性清理任务**

清理程序随 CM 镜像构建，入口为 `/usr/local/bin/system-backup-trial-cleanup`。只有独立 Job 持有清理权限。CM 管理端只能释放平台预先登记的暂停任务，不能选择库名或卷名。归档切换程序不能充当清理程序。

**适用范围**

- 仅支持已卸载的 Longhorn 工作区卷和技能库卷，两块 PV 的回收策略都必须为 `Delete`。策略为 `Retain` 时停止，保留原卷，不要通过修改回收策略绕过检查。
- 保留对应的原归档 Job、最新归档 Job 和相关不可变计划与环境 ConfigMap。最新归档必须已生成当前管理环境。恢复端 CM 以 `trial-app-profile` 和 `trial-archive-history` 卷挂载环境配置和归档清单。登记前确认清单完整，旧库和卷已停止写入，执行期间不要重新挂载或交给其他业务使用。
- 平台提供独立 ServiceAccount。只允许读取目标 Deployment、相关计划和环境 ConfigMap、清单和两个归档 Job，列出目标命名空间的 Pod，读取和更新本次清理 Job 的注解，读取及删除指定的两块 PVC，读取相应的 PV 和 `longhorn-system` 中的两个 Longhorn 卷。使用资源名限定权限，禁止直接删除 PV 或 Longhorn 卷。不得将权限授予 CM 或 AgentRuntime。
- 单独准备 MySQL Secret，键名为 `dsn`，指向旧归档库。使用只对该库直接授予 `SELECT` 和 `DROP` 的专用账号，确保库名中的下划线按字面量匹配，不允许全局权限或活跃角色。远程 TCP 连接要求验证 TLS 证书，镜像必须信任对应 CA。不要复用管理库或日常恢复账号。

**生成和登记**

先按前述盘点流程设置 `tool` 和 `query`。提供全部历史归档 Job、页面下载的登记文件、独立任务名称、包含清理程序的镜像摘要、ServiceAccount 和 Secret 名称。下面的命令只输出暂停任务草稿，不创建资源。

```bash
mysql -N -B "$management_db" -e "$query" |
  python3 "$tool" "$namespace" "$deployment" "$older_job" "$latest_job" \
    --cleanup-request "$request" --cleanup-job "$cleanup_job" \
    --draft "$worker_image" "$worker_account" "$database_secret" > cleanup-job.json
```

审核草稿中的原归档和最新归档 Job UID、恢复批次、环境版本、PV 名称及 UID，确保本次变更只影响目标归档。平台创建任务后保持暂停，保留 `clawmanager.io/cleanup-stage=waiting` 注解。不要手工解除暂停。再执行同一命令，去掉 `--draft` 和其后的参数及输出重定向，获取包含实际任务 UID 的登记 JSON。

将登记 JSON 设为管理端的 `SYSTEM_BACKUP_TRIAL_ARCHIVE_CLEANUP`，仅对该任务名授予 CM 读取和补丁权限。不要把登记输出写入归档清单。切换任务与清理任务不得指向同一归档。用户在管理页确认后，任务逐步清理工作区卷、技能库卷和旧库。每步重查环境、卷和旧库的恢复证明。只有确认 PVC、PV 和 Longhorn 卷均已移除才处理下一步。

**中断后核对**

保留任务、日志和原计划。下列命令只读取状态，不会重提清理。使用可查看目标服务全部库名的盘点账号。

```bash
mysql -N -B "$management_db" -e "$(python3 "$tool" --inspect-query)" |
  python3 "$tool" "$namespace" "$deployment" "$older_job" "$latest_job" \
    --cleanup-job "$cleanup_job"
```

`stage` 是任务最后记录的执行意图。`waiting` 表示尚未进入删除步骤。`removing-workspace`、`removing-skills` 和 `dropping-database` 分别表示准备或正在删除工作区卷、技能库卷和数据库。只有 `complete` 表示执行程序已确认完成。中断后替换 Pod 不会重新执行已记录的删除步骤。

`workspace` 和 `skills` 中，`present` 表示资源仍存在，`terminating` 表示回收中，`removed` 表示三层资源均已消失，`partial` 表示只剩部分资源，`replaced` 表示身份已变化。数据库 `not_visible` 仅表示本次盘点看不到该库，需结合账号权限和任务结果确认。遇到中断或不一致时停止操作，由平台逐项核对，禁止重置任务注解或直接重跑。

清理结束后，核对实际资源，更新平台盘点，移除已清理批次对应的新增记录和本次清理任务登记，撤销对应授权和专用账号。盘点完成前仍保护原备份副本。

**平台登记**

CM 负责检查当前恢复批次和停写状态，启动已登记的一次性 Kubernetes Job 并读取进度。实际归档、停写隔离和切换由平台的 Job 执行。登记脚本仅生成授权与绑定清单。没有符合下列约定的执行程序时，请保持未登记状态，沿用平台人工准备流程。

1. 从 **准备下一轮恢复** 下载 `readiness.json`，也可在目标管理会话读取 `GET /api/v1/admin/system-backup/trial/readiness`。确认 `runtime_admitted` 为真，记录 `reprepare.backup_id` 和 `reprepare.restore_run_id`。不要保存认证头。
2. 在目标命名空间创建独立、初始暂停、专用于本轮的归档 Job。使用独立的执行账号。设置 `spec.suspend=true`、`backoffLimit=0`、`parallelism=1`、`completions=1` 和 Pod 的 `restartPolicy=Never`。不得复用首次准备 Job。将以下注解写到 `spec.template.metadata.annotations`。

| 注解 | 值 |
|---|---|
| `clawmanager.io/trial-operation` | `archive-and-reprepare` |
| `clawmanager.io/trial-environment-revision` | `target.prepare.revision` |
| `clawmanager.io/trial-deployment-uid` | `target.runtime_activation.uid` |
| `clawmanager.io/trial-restore-run` | 本轮 `restore_run_id` |
| `clawmanager.io/trial-backup` | 本轮 `backup_id` |

3. 将集群实际返回的 Job JSON 保存为 `archive-job.json`，用当前登记配置生成清单。

```sh
python3 scripts/system-backup-trial-register.py --config registration.json --side target \
  reprepare-binding --job archive-job.json --readiness readiness.json > archive-binding.json
```

4. 核对清单中不可变 ConfigMap `trial-reprepare-<Job UID>` 的任务名称和 UID。使用镜像内的切换程序时，在目标 CM 容器的 `env` 中显式设置 `SYSTEM_BACKUP_TRIAL_REPREPARE_JOB_NAME` 和 `SYSTEM_BACKUP_TRIAL_REPREPARE_JOB_UID`，将对应值写入两个条目的 `value`。切换程序直接核对 Deployment 模板，无法从 `envFrom` 或 `valueFrom` 读取这两个值。保持当前恢复批次和部署身份不变。
5. 先只授予目标 CM 读取本轮 Job 的权限。确认下述检查模式通过后，再授予对该 Job 的 `patch` 权限，并在页面点击 **重新检查**。归档任务保持暂停，直到管理员确认。结束后撤销本轮绑定和授权，下一轮重新登记。

**使用镜像内的切换程序**

对单副本、Recreate 策略的 Lite 整站恢复端，可以在独立 Job 中运行 `/usr/local/bin/system-backup-trial-reprepare`。先按以下方式准备，完成检查后再允许管理员启动。

1. 提前准备新的业务库、只读账号、写入账号、运行账号、工作区和技能卷。新旧环境登记除版本、准备任务和这些资源外保持一致，沿用同一导入卷。原管理库与两轮业务库必须分开。将两份不可变登记文件分别挂载到 `/rotation/current/environment.json` 和 `/rotation/next/environment.json`。
2. 将不可变计划挂载到 `/rotation/plan/plan.json`。JSON 字段 `CurrentProfile`、`NextProfile` 是对应的 ConfigMap 名称，`Database`、`NextDatabase`、`ManagementDatabase` 分别是当前业务库、新业务库和原管理库。`Backup`、`Run`、`Job` 对应当前备份 ID、恢复批次 ID 和归档 Job 名称。`Claims` 将两轮工作区、技能卷和导入卷的 PVC 名称映射到 UID。`TeamArchives` 将每个团队的 `命名空间/Secret 名称` 映射到同命名空间的不可变副本名。副本保留原始数据与恢复摘要，另加注解 `clawmanager.io/trial-archived-run` 和 `clawmanager.io/trial-original-uid`，分别记录本次批次和原 Secret UID。
3. 将旧工作区、新工作区、新技能卷分别只读挂载到 `/rotation/old-workspace`、`/rotation/new-workspace`、`/rotation/new-skills`。执行账号需要能读旧工作区的运行凭证。沿用当前 DB_NAME、目标命名空间、存储类、隔离标记、源和目标数据库 UUID、运行激活摘要、受信任的 CA 和当前恢复只读连接。将 `SYSTEM_BACKUP_TRIAL_WORKSPACE_FILES_TARGET_ROOT` 指向旧工作区，将 `SYSTEM_BACKUP_TRIAL_NEXT_READ_DSN_FILE` 指向新库只读连接文件。无需数据库管理凭据。
4. Job 账号仅需读取登记的 PVC、列举本命名空间的 Pod、读取和修补指定 CM Deployment、读取对应团队的原 Secret 和副本并更新原 Secret。正式任务设置 `ROTATION_MODE=apply`，通过 Downward API 将 Pod 的 `batch.kubernetes.io/controller-uid` 标签注入 `JOB_UID`。先在单独的检查 Pod 中使用 `ROTATION_MODE=check`，传入正式暂停任务的 UID。检查模式只核对条件并请求服务端模拟变更，不中断业务。通过后再开放 CM 对该 Job 的 patch 权限。
5. 确认归档后，程序暂停目标 CM，等旧 Pod 退出后重新核对，随后交接团队凭据并切换至管理库和新卷。旧数据原地保留，没有额外复制整个数据库或卷。若交接中断，按任务日志核对 CM 副本、卷、数据库和团队凭据，保留归档副本，禁止直接重复执行。

**从管理页接管归档环境**

展开 **环境归档**，在已登记的一行点击 **恢复归档时的环境（先预检）**。检查会读取归档数据库、存储卷、团队凭据和原包，并模拟切换。预检通过后，点击 **恢复归档时的环境**，核对归档名称和影响，确认后才会中断管理入口。切换成功后使用归档环境的账号重新登录。取消确认会保留预检结果。预检会显示最近检查到的步骤。若出现失败，最近一步可帮助管理员排查，具体原因请核对任务记录。确认切换后保持该页打开。页面会在断线时自动查询，最长约 10 分钟。只有恢复端核对了本轮批次和接管任务，页面才会显示启动成功。超时后可点 **重新检查**，不会重新发起切换。

下列两种操作的恢复范围不同。

| 操作 | 恢复内容 |
| --- | --- |
| 恢复备份时的数据（先预检） | 重新检查导入包，按原包时间点发起普通恢复 |
| 恢复归档时的环境（先预检） → 恢复归档时的环境 | 继续使用旧数据库、工作区、技能卷和团队凭据，保留归档前已落盘的更改 |

**为页面登记接管任务**

平台每次为一个归档批次准备下文的不可变计划与两个独立 Job。在两个 Job 的 metadata.annotations 中将 `clawmanager.io/resume-stage` 初始化为 `waiting`，通过 Downward API 将 Pod 标签 `batch.kubernetes.io/job-name` 和 `batch.kubernetes.io/controller-uid` 分别作为 `JOB_NAME`、`JOB_UID` 传给工作容器。工作账号回报步骤需要对这两个明确命名的 Job 具有 patch 权限。步骤回报失败时仍会继续核查数据和执行原有保护。请保留正式任务的 UID 注入，页面依赖它识别切换后的站点。

为避免重复切换，两个 Job 都必须初始暂停，单次执行，重试次数为零，容器重启策略使用 `Never`。各自只包含一个工作容器，使用相同计划和固定镜像，`ROTATION_MODE` 分别使用 `resume-check`、`resume-apply`。在 Job 的 Pod 模板上使用以下 `clawmanager.io/trial-` 前缀注解。

| 后缀 | 值 |
| --- | --- |
| environment-revision | 当前管理环境 revision |
| deployment-uid | 当前 CM 的 Deployment UID |
| operation | 对应的 ROTATION_MODE |
| backup、restore-run、digest | 归档备份 ID、恢复批次 ID、成功恢复时的密文摘要 |

在 CM 的 `SYSTEM_BACKUP_TRIAL_ARCHIVE_RESUME` 中登记 JSON 对象。字段为 `revision`、`restore_run_id`、`backup_id`、`ciphertext_sha256`，以及分别带有 `name` 和 `uid` 的 `check` 与 `apply` 对象。计划中的 generation 必须是完成登记发布后的实际值。仅为这两个指定名称的 Job 授予 CM 服务账号 get 和 patch 权限。保留登记任务供查询，撤销时先移除登记再回收权限。若预检或接管失败，先核对现场，再以新任务和 UID 重新登记。不要重置原任务状态或直接修改旧卷。

**重新启用已归档的 Lite 环境**

若要继续使用归档前最后一次停写时的业务数据，由平台在恢复管理模式下执行接管。接管使用旧库、工作区卷、技能库卷和团队凭据。原包和运行凭证仍须保留。仅存在于内存、临时 Redis 或其他外部服务的数据无法由此重建。接管后业务会继续写入这套旧库和旧卷。若还需保留归档时点的独立副本，先另行做一致性快照。

1. 正式接管前，在管理端暂停接收新请求，确认无导入、恢复、清理或运维任务。核对已完成的归档 Job、部署 UID、批次、旧卷 UID 与不可变团队凭据副本。确认当前恢复库及卷为空，团队凭据槽为空。当前环境已有业务时停止操作，不要为通过检查清库或清卷。
2. 使用上述归档任务的执行程序和只读数据库连接。为本次接管另建不可变计划。仍将归档侧作为 `CurrentProfile`、`Database`，当前空管理侧作为 `NextProfile`、`NextDatabase`，两侧的 PVC 与凭据必须不同。沿用原运行批次、原激活摘要、备份 ID、团队副本及归档卷 UID。两边的目标 CM 镜像均须与当前部署一致。如果镜像已变，复制旧配置并仅更新目标 CM 镜像，保留原配置。当前管理配置名须与实际挂载一致。不要修改 AgentRuntime。
3. 在同一计划目录添加 `resume.json`，其中 `generation` 为当前 CM Deployment 的 generation，`restore_run_id` 为归档批次，`task_id` 和 `ciphertext_sha256` 取自该批次对应的成功恢复记录。在工作程序中设置 `SYSTEM_BACKUP_TRIAL_ARCHIVE_RUN` 为该批次，沿用原来的 `SYSTEM_BACKUP_TRIAL_RUNTIME_ACTIVATION_SHA256`。除前述三个卷外，将旧技能卷只读挂载到 `/rotation/old-skills`，并将 `SYSTEM_BACKUP_TRIAL_READ_DIR`、`SYSTEM_BACKUP_TRIAL_KEY_FILE` 分别指向只读导入卷和密钥文件。读取导入包时，为检查容器在 Pod 的 `securityContext.supplementalGroups` 中添加导入文件的只读属组，不更改卷上文件的所有权或权限。检查与执行期间保持旧环境停写，禁止其他客户端挂载或写入。
4. 先运行 `ROTATION_MODE=resume-check`。这会验证两个库、运行凭证、导入包和卷绑定，并由 Kubernetes 模拟 CM 与团队凭据更新。检查不会启动旧站。确认无误并取得切换授权后，使用相同计划运行一次性任务，设置 `ROTATION_MODE=resume-apply` 和 `SYSTEM_BACKUP_TRIAL_CONFIRM_ARCHIVE_RUN` 为所选批次，关闭自动重试。管理入口会中断，程序在 CM 停止后再次检查，随后恢复团队凭据并重新挂载原环境。
5. 切换后保留已挂载的目标配置，不要将它作为临时检查文件清理。核对部署状态、登录入口、工作区、技能库及团队历史，重新盘点归档清单并移除正在使用的环境。若凭据交接或启动失败，保持两边数据完整，核对 CM 当前模板、批次标记和团队凭据后人工处理。不要重复执行或删除运行凭证。

**归档任务的执行约定**

- 任务须按恢复批次互斥执行，在阻止新写入后重新验证部署 UID、恢复批次、数据库、工作区和停写状态。CM 的请求前检查无法锁住后续写入。身份不一致或仍有活动时中止，保留原站。
- 保留旧恢复库、工作区、技能文件、团队数据及其恢复凭据，记录归档位置并校验可读性。保留已导入的备份包。禁止清空旧库、删除运行凭证来绕过保护或修改源端。
- 按 5.2 至 5.5 准备新的空恢复库及隔离存储。验证迁移、读写和运行连接、空业务表与管理入口后再交接。任务必须可辨认重复执行和中断状态，失败时保留可回退的旧环境。Job 结束后仍需验证管理入口。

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

目标运行入口首次启动时会核对恢复后的业务库。确认 `/api/v1/trial-runtime` 返回本次备份 ID，再在 **AI 网关 → 模型** 为恢复账号核对或配置可用的聊天模型。

**同一恢复端复用上轮模型（可选，仅限 Lite 站点）**

默认不跨库迁移模型密钥。首次接入、不同信任域或没有可用旧库时，继续在恢复端手动配置。备份端无需连接旧恢复库。若同一恢复端已有经过验收的旧业务库，管理员可在本轮启用运行入口前登记复用计划。只对受信任的备份和已获准使用这些模型的恢复用户启用。

使用登记脚本时，在目标接入请求中添加 `gateway_reuse`，已有完整登记文件时写在 `target.prepare.gateway_reuse`。下面的示例选用了旧库的 2 号和 5 号模型。

```json
{
  "backup_id": "0123456789abcdef0123456789abcdef",
  "previous_database": "cm_drill_trial_old",
  "previous_read_secret": "previous-restore-reader",
  "model_ids": [2, 5]
}
```

脚本根据本轮目标库和上轮只读 Secret 生成以下设置并挂载凭据。无需在登记文件填写密码或模型密钥。

- `SYSTEM_BACKUP_TRIAL_GATEWAY_REUSE` 填写本轮计划，例如 `{"backup_id":"0123456789abcdef0123456789abcdef","previous_database":"cm_drill_trial_old","target_database":"cm_drill_trial_next","model_ids":[2,5]}`。使用真实备份 ID、库名和旧模型的数字 ID。两个库必须位于同一目标 MySQL 服务器且名称不同。
- `SYSTEM_BACKUP_TRIAL_GATEWAY_REUSE_DSN_FILE` 指向只读挂载的上轮恢复读账号 Secret 中的 DSN 文件。只挂给目标 CM，禁止使用管理账号。沿用目标的运行池登记及内部网关地址。确认首次启动完成后移除这两个设置和上轮只读挂载，后续重启不依赖旧库。

模型列表最多 256 项。仅允许已启用、对全部用户开放且无单独用户授权记录的模型。目标目录必须为空，备份包含 AI 网关目录时请将列表设为 `[]` 并在目标另行核对密钥。不会用旧凭据填充备份中的任意地址。首次启动时，所选模型的连接设置、凭据、别名和模型引用与首次启动记录一起提交。若登记错误、模型不可用或目录冲突，事务回滚。修正登记或移除复用配置后重新启动目标 CM，无需重新导入。

同一计划还会核实个人 OpenClaw 实例与上轮账号、实例名称和编号、内部网关及旧令牌摘要是否一致。仅对尚未启动、未绑定的实例清除可确认由 CM 生成的旧模型条目，首次启动实例时由运行池重新生成。配置不匹配时保留原文件，请核对目标 CM 日志中的实例编号。该步骤不修改原备份或旧库。

使用恢复后的账号在目标运行入口登录，按[恢复验收](#restore-acceptance)核对实例与内容。可以再用另一个普通账号核对实例访问范围。

<a id="hermes-lite-runtime-pool"></a>
### 5.7 恢复端 Lite 运行池

#### 首次接入时按需创建

备份端无需预先准备运行池。新恢复端使用 `bootstrap-target` 时，可在 `target-setup.json` 增加下面的 `runtime_pools` 对象。省略时沿用原来的手动接入方式。下例中的镜像、网段和资源名必须换成目标环境的实际值。

```json
{
  "runtime_pools": {
    "agent_secret": "trial-runtime-agent",
    "backend_service": "cm-backend",
    "trusted_proxy_cidrs": "10.42.0.0/16",
    "images": {
      "hermes": "registry.example.org/hermes-lite@sha256:<64位小写十六进制摘要>"
    }
  }
}
```

- `images` 只填写目标管理员确认过的 Lite 镜像。支持 `hermes`、`openclaw`、`opencode` 和 `deepseek-harness`。每种类型需单独登记。Pro、容器槽位和需要专用安全配置的实例不走此流程。
- 按下文准备内部 Service、`clawmanager-frontend`、Redis 和专用 Secret。控制与上报凭据必须不同，各至少 32 字节。代理网段只包含可信代理。共享卷使用 ReadWriteMany，或使用 ReadWriteOnce 并通过 `kubernetes.io/hostname` 固定目标 CM 所在节点。
- 先按首次接入流程生成登记文件。核对 `target.prepare.runtime_pools` 中的 PVC UID、PV 名、镜像和 Secret 名再应用。此选项会让专用 CM 账号具备目标命名空间内列出和创建 Deployment 的权限，以及检查 Pod、ReplicaSet 和指定服务的读取权限。创建权限适用于整个命名空间，只在专用隔离环境启用。
- 数据恢复成功后，管理员启用运行入口，CM 首次校验通过才会为备份中需要的类型各创建一个缺失的池。已有同类型池或同名资源保持不变。实例保持停止。CM 重启不会自动补回已删除的池。归档换卷后必须重新核对登记和已有池的挂载，旧卷登记不能用于新卷。
- 配置了 `SYSTEM_BACKUP_TRIAL_RUNTIME_POOLS` 的隔离恢复端，在恢复管理阶段对已认证的运行池注册和实时上报返回 HTTP 503。提前启动的 Agent 会按自身重试间隔继续注册。业务入口启用后，确认 `/api/v1/trial-runtime` 返回本轮备份 ID，再在 CM 中逐个核对运行池登记和空闲容量。
- 若启用后持续收到 404 或 409，检查本轮数据库中的运行池编号、命名空间、Pod 名称和上报的 UID。旧版 CM 已接受过注册的 Agent 可能仍持有旧库编号。仅在确认对应池没有实例绑定、没有进行中的运行操作且新卷挂载正确后，才可按类型重启未登记的空闲池。不要手工补写数据库记录。
- 在 CM 日志中搜索 `trial pool bootstrap`。`created` 表示集群接受了创建请求，`existing_pool_preserved` 表示保留现有池，`unregistered` 表示缺少有效登记。遇到其他错误先核对卷、权限、服务和未完成的运行操作，再按下文补齐。逐个确认 Deployment 就绪和 Agent 上报后，手动启动样例，核对历史会话和工作区文件。

- 新建池通过 Kubernetes 的 `metadata.uid` 向 Agent 提供 `POD_UID`。旧池缺少 UID 时，CM 在启动时核对注册记录、当前 Pod、所属控制器以及工作区挂载和卷标识。核对通过才补齐 UID。若停止实例时提示 `runtime source identity unavailable`，请检查 CM 日志中的 `trial pool identity`，核对登记和读取权限，勿手动填写 UID。
- 自动登记会使用 `backend_service` 生成 CM 和 Hermes 共用的控制入口、Agent 控制地址及模型网关地址。使用自定义内部服务名时，直连列表会保留 CM 默认内部地址并加入该服务的完整集群域名。若部署已有同名配置，先核对差异，保留现场需要的代理限制。
- 验收时，每种已恢复的 Lite 类型各选一个实例。团队实例从团队管理页启停，个人实例使用所属账号进入会话。OpenCode 需要独立访问地址，可按[独立浏览器端口](browser-origin-ports.md)配置。核对备份文件后发送一条测试消息，确认模型实际回复，再停止并启动，按原会话核对消息与回复。仅启动成功、看到模型列表或看到用户消息均不足以证明模型调用成功。
- 若自动选择模型返回 `no eligible model for automatic routing`，先查看网关审计的拒绝原因。`secure_model_required` 表示请求需要已获批准的安全模型。核对目标端的模型授权及安全要求，不能为通过测试而将未经批准的模型标为安全。

#### 手动接入 Hermes Lite 运行池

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
- 首次启动实例前，在目标运行入口的 **AI 网关 → 模型**（`/admin/models`）核对或配置可用的聊天模型，确认实例归属的恢复账号有使用权限。实例显式引用某个模型时，核对目标可用的模型标识。模型网关地址使用目标内部服务。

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
| 切换到隔离运行后要再做一轮导入 | Lite 整站目标可按 5.5 在 **备份与恢复** 检查归档任务。未登记时由平台准备管理入口和新的空恢复库。 |
| 恢复后进入 **恢复结果** | 在 **我的实例** 中打开对应实例。按[恢复验收](#restore-acceptance)检查原生应用中的历史与文件。 |
| Hermes 页面从父会话入口打开续会话 | 这是 Hermes 的会话展示方式。选定续会话的内容可在该入口核对。 |
| 需要复验或提报故障 | 保留备份 ID、任务 ID、摘要和配置检查报告。通过独立渠道交接测试账号凭据或密钥。 |
