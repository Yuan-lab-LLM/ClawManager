# 仅备份模式的两阶段恢复测试

[TestDeferredSiteMySQL](../../backend/internal/systembackuptrial/deferred_site_mysql_test.go) 用于验证源端消失后，先前的 Lite 定时备份还能否在新库恢复。首次安装和日常使用见[用户手册](../backup-trial-user-guide.md)。

## 测试边界

在两个先后创建的临时 Linux Pod 中运行同一份 Go 测试程序，分别选择 `-test.run '^TestDeferredSiteMySQL$' -test.v -test.timeout 7m`。没有设置阶段的普通测试会跳过本用例。两个阶段各使用全新的一次性 MySQL 8.4，限制在 Pod 内的 `127.0.0.1:3306`。测试会创建数据库及专用账号，务必使用可整体销毁的测试库。两次服务的 UUID 应不同。

测试使用实际数据库迁移、权限、调度器、加密归档和恢复代码。凭据写入测试进程内的 Kubernetes Secret 模拟客户端。导入通过真实 HTTP 处理函数在进程内执行。此测试不更新 CM Deployment，不启动 AgentRuntime，也不验证浏览器登录。默认步骤覆盖离线导出。选用下方的对象存储流程时，使用实际的 HTTPS 上传、按版本读回和离线取回。

## 共同输入

- `TRIAL_DEFERRED_PASSWORD_FILE` 指向当前临时 MySQL 的本地管理员密码文件。通过受保护的挂载提供，禁止写入测试日志。
- `SYSTEM_BACKUP_TRIAL_ENVIRONMENT_PROFILE_FILE` 指向本阶段的服务端环境摘要 JSON。使用 `deferred_target: true`、对应的 `side`、有效的 Lite 源端登记和实时卷 UID。测试直接准备数据库，摘要中省略 `prepare_job`。正式部署继续使用登记脚本绑定准备任务。
- `SYSTEM_BACKUP_TRIAL_READ_DIR` 指向本阶段专用归档卷的只读挂载。另将同一卷挂载到独立的可写路径。两阶段的归档卷必须相互独立。
- `TRIAL_DEFERRED_ESCROW` 是单独保管密钥的文件路径。源端独占创建，目标端只读。禁止随交付包一起保存。

## 第一阶段

设置 `TRIAL_DEFERRED_PHASE=source`，摘要中不提供目标端。配置 `SYSTEM_BACKUP_TRIAL_WRITE_DIR` 为源归档卷的可写路径，`SYSTEM_BACKUP_TRIAL_PREPARE_WORKSPACE_DIR` 和 `SYSTEM_BACKUP_TRIAL_LITE_SITE_SOURCE_ROOT` 为只读手动快照挂载。将实时卷只读挂载到 `/var/run/clawmanager-trial/schedule-source` 并将 `SYSTEM_BACKUP_TRIAL_SCHEDULE_WORKSPACE_ROOT` 设为该路径。源 Pod 的服务账号需能读取登记的 PVC 身份。

测试创建三个已停止的 Lite 实例。提前在下列实时目录放置同名标记文件，内容不带换行，手动快照中不放这些文件。

| 相对实时卷的目录 | 文件内容 |
| --- | --- |
| `hermes/user-10001/instance-20001/home/workspace` | `schedule-workspace-1-revision-2` |
| `openclaw/user-10002/instance-20002/home/workspace` | `schedule-workspace-2-revision-2` |
| `opencode/user-10003/instance-20003/home/workspace` | `schedule-workspace-3-revision-2` |

等待调度器领取任务并完成独立读回。记录日志中的源库 UUID 和备份 ID。保存源端摘要和该 ID 的 `.receipt`、`.trial`、`.lite` 文件，逐一核对复制前后的摘要，并确认密钥已独立保管。只销毁本次临时源 Pod 和临时库，保留原工作区和快照卷。

## 可选 · 用独立的 S3 兼容存储代替离线导出

1. 按[用户手册](../backup-trial-user-guide.md)中的自动复制配置在源端摘要设置 `source.offsite_secret`，仅将本轮专用的配置文件提供给源测试进程，通过 `SYSTEM_BACKUP_TRIAL_OFFSITE_CONFIG_FILE` 指定路径。使用私有 CA 时配置 `SSL_CERT_FILE`。测试桶必须启用版本管理，保留取回权限的账号与源端账号分开。
2. 第一阶段会等待后台任务完成并核对 MySQL 历史回执和对象版本。保存测试输出 `offsite` 行中的对象路径、版本、长度和整个交付包的 SHA-256。该摘要与单个归档文件的摘要不同。密钥需单独托管和复核。若超时或缺少已验证的回执，保留源端并排查存储访问和任务记录。
3. 确认远端版本存在后，移除本次临时源 Pod、临时库和测试本地归档。保留原工作区和快照。用独立账号按记录的版本下载交付包，核对文件长度和 SHA-256。从第二阶段第 2 步继续。目标 Pod 无需源端存储凭据，不能挂载源端归档卷。
4. 验证权限不足的场景时，可以把空目标卷设置为测试进程可写、但无法继承其属主的目录。对于需要新建多层目录的 Lite 实例，预检应返回 `workspace_files` 且不留下探测目录。正式恢复使用新的空目标卷，恢复进程应能还原父目录及归档内的文件属主、所属组和权限。预检仅探测需要创建目录的父路径，完整的文件属性校验仍在恢复过程中执行。

### 直接从异地存储演练

本模式使用只含本轮一个备份的专用测试桶。源阶段完成并核对对象回执后，保管密钥，销毁本轮临时源库及本地归档。在本轮新建的恢复 Pod 内单独提供只读账号的 `config.json`，使用 `TRIAL_DEFERRED_READER` 指定路径，设置 `TRIAL_DEFERRED_VERSION`、`TRIAL_DEFERRED_SHA256` 为上一步记录的版本及整包摘要，按需提供 `SSL_CERT_FILE`。不要设置 `TRIAL_DEFERRED_BUNDLE`、`SYSTEM_BACKUP_TRIAL_OFFSITE_CONFIG_FILE` 或源库连接。跳过下面的离线打包和本地文件输入，保留其余目标设置。

测试会通过恢复列表查找唯一版本，核对 ID 和版本，流式导入并核验整包摘要。随后执行预检、真实数据库恢复和三类实例工作区校验。恢复容器应具备在空恢复卷还原文件属主、组和权限的能力。不要为演练放宽原业务卷权限。若预检返回 `workspace_files`，修正临时卷权限后用新的临时库复测。

## 第二阶段

1. 在没有源端数据库、业务卷和解密密钥的条件下，按[离线导出步骤](../backup-trial-user-guide.md#源端-cm-已不可用时)将保存的原件打成一个交付包。
2. 配置 `TRIAL_DEFERRED_PHASE=target`，摘要保留原源端信息，补齐隔离目标。设置 `SYSTEM_BACKUP_TRIAL_SOURCE_UUID` 为记录的源库 UUID，禁止设置源端 DSN。设置 `SYSTEM_BACKUP_TRIAL_RESTORE_ISOLATED=true`，按登记填写 `SYSTEM_BACKUP_TRIAL_RESTORE_NAMESPACE` 和 `SYSTEM_BACKUP_TRIAL_RESTORE_STORAGE_CLASS`。
3. 将 `SYSTEM_BACKUP_TRIAL_PREPARE_WORKSPACE_DIR` 和 `SYSTEM_BACKUP_TRIAL_WORKSPACE_FILES_TARGET_ROOT` 指向同一个空的可写工作区。设置 `TRIAL_DEFERRED_IMPORT` 为目标归档卷的可写路径，`TRIAL_DEFERRED_BUNDLE` 为交付包路径，`TRIAL_DEFERRED_ID` 为备份 ID，`TRIAL_DEFERRED_MARKER` 为标记文件的文件名。单独提供托管的密钥。
4. 测试通过的条件包括导入和预检成功、恢复后数据库独立复核通过、三个实例归属正确且均已停止、三个标记文件内容逐字节符合预期。清理本次临时目标 Pod、测试数据库、测试归档、密钥副本及构建产物。
