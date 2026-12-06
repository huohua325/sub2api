# v0.2.27 及主线合并与远端 CI 发布

2026-12-04 将上游 `Wei-Shaw/sub2api` `main`（`v0.2.27` 发布及后续 75 个提交）的固定提交
`484625a239c348a4014cd1a8b6b95ef9f8f996b8` 合入 MILE Lab 正式分支基线
`ab2fc24c05caa7b91209fa3306e4e75f59d54133`。真实双父合并提交为
`a7ef2931e4bdc163ddb183ff64f62c10454775f2`（保留完整双父历史，共纳入 **159** 个上游提交，
涉及 **326** 个文件，**0 新增数据库迁移、0 Ent Schema 变更**，仅常规安全依赖升级
`dompurify 3.5.0`（`GHSA-hrxw-jjj6-2g2j`）与 `golang.org/x/image v0.45.0`）。
上一上游基线为 `v0.2.26`（`f53641e53c8da5efd959595c1eac696bdc0a3a57`），详见
[11 月 30 日记录](UPSTREAM-SYNC-2026-11-30.md)。

> [!NOTE]
> **显式跳过上游顶端单条提交 `f7ec8b3ce`（PR `#8302`）**：在合并前定向测试中发现，
> 上游 `origin/main` 顶端提交 `f7ec8b3ceef2076f2d8ee8e5ec702cbf099149d9`（合并了较早的
> `ee99ee1e2`）未基于 `#9208` 更新，导致上游自带的两条 WebSocket `previous_response_id`
> 续接测试（`TestOpenAIResponsesWebSocket_CurrentTurnReplayAfterContinuationIsNotRejected`
> 与 `TestOpenAIResponsesWebSocket_GrokFirstFramePreviousResponseIDNotRejectedByOpenAIStickyCheck`）
> 回归失败，且会影响 Grok WebSocket 首帧续接。本次改以 `origin/main~1`
>（`484625a239c348a4014cd1a8b6b95ef9f8f996b8`）作为真实双父合并基线，后续上游修复 `#8302` 后
> 可无冲突增量合入。

## 纳入的主要上游改进

- **安全与鉴权加固**：`dompurify 3.5.0`（修复 `GHSA-hrxw-jjj6-2g2j`）、`golang.org/x/image v0.45.0`、
  自定义 API Key 创建存在性探测防护（`#9225`）、内容风控排除账号检索与账号级门禁。
- **Grok 与调度稳定性**：调度缓存投影保留解析后的 Grok `subscription_tier`（`50eb7befe`），
  与 MILE Lab 4 层母账号订阅降级守护协同；WebSocket `previous_response_id` 失败显式报错与
  当前轮故障切换重放（`#9208`）。
- **Codex 客户端兼容**：移除新版 Codex CLI 废弃的顶层配置键（`disable_response_storage`、
  `windows_wsl_setup_acknowledged`、顶层 `network_access = "enabled"`），改为
  `[sandbox_workspace_write]\nnetwork_access = true`（`5620cd6ba`）；支持 Codex 模型目录自动刷新
  与 CC-Switch Codex 传输选择。
- **运营与可靠性**：低余额提醒按扣费单号去重（`#9146`）、管理端用户列表全局服务端用量排序
  （`#9247`）、`reasoning-only completed` 流式处理、代理熔断诊断及 Antigravity `Retry-After` 处理。

## 冲突取舍与定制保留

本次合并共出现 **7 处冲突**，另有 50 个双边自动合并文件逐项审计，全部 MILE Lab 定制完整保留：

- `backend/internal/service/batch_image_public.go`：顺序保留 MILE Lab
  `ValidateGlobalAIExperimentProtocol` 实验协议门禁与上游 `checkAccountModerationHook` 账号风控校验。
- `backend/internal/service/openai_live.go`：顺序保留 MILE Lab `ValidateGlobalAIExperimentProtocol`
  与上游 `checkAccountModerationHook`（失败路径均释放 `selection.ReleaseFunc`）。
- `backend/internal/service/openai_gateway_response_handling.go`：采纳上游
  `afterOutputFailureRecorded` 去重与 `openAIStreamFailedAfterOutputKind` 分类，同时保留 MILE Lab
  向 `recordOpenAIStreamUpstreamError` 透传 `resp.Header` 的白名单诊断参数（含 EOF 裸错误兜底分支）。
- `backend/internal/service/content_moderation_cyber_test.go`：采纳上游 `t.Cleanup(svc.Stop)` /
  `svc.Stop()` 后台协程退出清理修复。
- `frontend/src/components/keys/UseKeyModal.vue` 与 `frontend/src/utils/connectionConfig.ts`：
  保留 MILE Lab 统一共享的 `generateCodexFiles` 与 `milelab` 统一编程单文件模板，同时按上游
  `5620cd6ba` 去除废弃顶层配置键并补充 `[sandbox_workspace_write]\nnetwork_access = true`。
- `frontend/src/views/user/KeysView.vue`：保留 MILE Lab `route`、`connectionKey` 与
  `showUseKeyModal = computed(...)`，移除已被上游 `pendingCcsRow !== null` 取代的未用变量
  `showCcsClientSelect`。
- `frontend/src/views/user/UsageView.vue`：合并 MILE Lab 学生端费用隐藏 `:hide-cost="!showMoney"`
  与上游 `v-if="usageStats"` 加载/不可用兜底提示。

自动合并的 `openai_gateway_handler.go`、`grok_audio.go`、`grok_media.go`、`openai_ws_forwarder_ingress.go`、
`gateway_usage_billing.go`、`billing_service.go`、`routes/admin.go`、`routes/gateway.go`、
`deploy/docker-compose*.yml` 均核对无误：额度预留/结算、实验计费、4 层母账号降级守护、
`quotaudit`、工作室原生网关与冻结 Compose 语义全部 intact。

## 验证与远端 CI 构建

- **本地定向验证**（Go 1.27.4）：`go vet`（`./cmd/server`、`./internal/quotaudit/...`、
  `./internal/repository`、`./internal/service`、`./internal/handler/...`、`./internal/server/...`）零告警；
  `./internal/quotaudit/...`、`./internal/server/routes/...`、`./internal/repository` 单测与完整测试二进制编译、
  `./internal/handler/admin`、`./internal/handler`（含 `#9208` 两条 WS 续接测试）、
  `./internal/service`（含 `TestOpenAIWS`、订阅守护、内容风控与流式处理）全部通过。
- **GitHub Actions 远端 CI**（Run ID **`47294882743`**，分支
  `release-candidate/v0.2.27-main-20261204`，源码提交 `a7ef2931e4bdc163ddb183ff64f62c10454775f2`）
  一次性全绿通过：
  - `frontend-validate`（`08:08:03Z -> 08:13:24Z`）：只读 `lint:check`、`check:i18n`、全量 `vitest`、
    `vue-tsc -b`、`vite build`（202 项前端资源）全部通过。
  - `quota-postgres-race`（`08:08:03Z -> 08:12:06Z`，隔离 PostgreSQL 18）：
    **170 通过、0 跳过、0 失败**（`test_exit=0`）。
  - `package-candidate`（`08:13:26Z -> 08:19:27Z`）：定向网关/鉴权/守护/上游单测 + Linux/amd64
    内嵌前端不可变二进制组装通过；版本 `0.2.27-mile.20261204.rc-a7ef2931e`，
    程序 SHA256 `10a0eb990f769c981086d5daf47e7a6517d83975f3b4bf38766af49b7a55f4d4`，
    压缩包 SHA256 `c0e5cc6967bd8099dca7244d83a6cca5416e9189d2a6c470fd6b420a0634f1c2`，
    324 项迁移目录哈希 `b872112655716111b988e76768245031995a6d30a8bfd34de223ed9569b7e9db`（与线上完全一致）。

## 线上部署与核对（2026-12-06）

2026-12-04 已由服务端 `mile-release-worker.service` 直拉 CI 制品并暂存；2026-12-06 重新执行
只读基线预检通过后，通过 `release_worker.py apply --release-id 0.2.27-mile.20261204.rc-a7ef2931e-a7ef2931 --approve`
完成切换（零本地编译、零本地上传）：

- 运行版本：`0.2.27-mile.20261204.rc-a7ef2931e`
- 源码提交：`a7ef2931e4bdc163ddb183ff64f62c10454775f2`
- 上一线上基线 SHA256：`a15e397449e14ce31ac0b93df94d5410c0ff8d55cce78889ef61cc931e3a485c`
- 当前线上程序 SHA256：`10a0eb990f769c981086d5daf47e7a6517d83975f3b4bf38766af49b7a55f4d4`
- 发布目录：`/opt/sub2api/releases/0.2.27-mile.20261204.rc-a7ef2931e-a7ef2931`
- 备份目录：`/opt/sub2api/backups/before-0.2.27-mile.20261204.rc-a7ef2931e-a7ef2931-20261206T080333988876Z`
- 数据库全量备份：`database.dump` **94,677,695** 字节，SHA256
  `38d06f0556b1b49463c67cb5645ba207be6e1f3900462d02fcbb203bb7e6d455`
- 切换前后持久数据完整性核对（`as_of = 2026-12-06T08:04:13.921431+00:00`）：
  - 数据库迁移保持 **324** 项不变；Codex / Grok 准入保持双 **`shadow`**；冻结 Compose 与环境变量哈希一致；
    `app_healthy=true`、`memslides_healthy=true`、剩余磁盘 14.45 GB。
  - 不可变审计表完整保留：5 条已确认重置事件、1 条容量事件、2 条对账记录、31 条冲正分录、24 条个人锚点、
    4 条个人重置记录（18,423 条关联请求）。
  - 持久业务表完整保留并持续承接实时流量：102,727 条 `coding_quota_requests`、
    99,792 -> 99,793 条 `coding_quota_reservations`、399,001 -> 399,003 条 `coding_quota_reservation_events`、
    99,632 条 `coding_quota_billing_tasks`、50,739 条 `experiment_quota_charges`、
    13,260 条 `experiment_quota_attempts`、37,271 条 `experiment_quota_settlement_events`、
    31 个 API Key、16 个分组、2 条统一编程路由。
- 公网与端到端验收：
  - `verify_public_manifest.py` 校验 `https://sub2api.172.104.117.114.sslip.io` 全部 **205 项**资源
    哈希一致，0 失败。
  - 工作室公网深链重定向（`303`）、`native-status`（`configured` / `token_loaded` / `runner_reachable` 全真）、
    票据换取（`303` + `Set-Cookie`）均通过。
  - Usage Monitor 实时母账号状态正常：Codex `#5`（`chatgpt pro 100`）`39.0000%`、Grok `#14`
    （`Grok Build milelab`）`supergrok_plus` `4.0000%`，两者 `subscription_alert` 与 `meter_anomaly` 均为 `null`。
  - Grok `#14` 近 7 日只读异常审计预览：`episode_count=1`、`entry_count=24`、`already_corrected_count=24`、
    `pending_entry_count=0`、`pending_credit=0`、`finding_count=0`；`resync-subscription` 与
    `quota-audit/apply` 未确认请求均按预期返回 `400`。

## 回退说明（零数据覆盖）

因本次为 **0 迁移**发布，如需回退仅替换二进制回前一稳定目录
`/opt/sub2api/releases/0.2.26-mile.20261203.rc-bfa435c15-bfa435c1`（SHA256 `a15e3974...`）并重启容器，
**严禁使用旧 `database.dump` 覆盖生产数据库**，确保回退期间新增的订阅账本、预留、实验计费与重置事件完整保留。
