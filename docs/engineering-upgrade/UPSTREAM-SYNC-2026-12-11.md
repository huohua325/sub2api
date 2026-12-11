# v0.2.28 及主线合并与远端 CI 发布

2026-12-11 将上游 `Wei-Shaw/sub2api` `main`（`v0.2.28` 发布及后续 3 个提交）的固定提交
`741c287a78c0d70dbfeaed0c7d2ee7a84f962495` 合入 MILE Lab 正式分支基线
`7b91e39681ed318527c71ee2fbc263d2d891e2d1`。真实双父合并提交为
`163579686a29775aaff3ce95b416ba0e2ce53695`（保留完整双父历史，共纳入 **171** 个上游提交，
涉及 **335** 个文件，包含 **1 条纯增量零 DML 数据库迁移**
`backend/migrations/243_ollama_cloud_channel_monitor_provider.sql`）。
上一上游基线为 `v0.2.27+75`（`484625a239c348a4014cd1a8b6b95ef9f8f996b8`），详见
[12 月 4 日记录](UPSTREAM-SYNC-2026-12-04.md)。

## 纳入的主要上游升级

- **WebSocket 与连续会话修复**：合入上游针对 `#8302` 回归的官方修复（PR `#9256`）与
  HTTP 桥接窗口/委派修复（PR `#9214`），彻底补回上一轮主动跳过的 `f7ec8b3ce` 及后续修复。
- **生图与多模态**：统一 `gpt-image-2.6` 生图链路修复（PR `#9253`）、Gemini 兼容 PDF /
  Responses Grounding 修复（PR `#9278`）、xAI/Grok 大输入处理修复（PR `#9255`）。
- **传输压缩与流式健壮性**：Codex 请求 zstd 压缩（PR `#9212`）、上游请求 gzip 压缩（PR `#9261`）、
  SSE 读取 panic 恢复（PR `#9284`）、非流式 Responses 用量计费修复（PR `#9275`）、
  capacity-shed `Retry-After` 修复（PR `#8560` / `#9252`）。
- **安全与多平台**：`vue-i18n` 安全漏洞修复（`GHSA-9qc3-h48f-7h96`，PR `#9269`）、
  Composite 复合分组对 `ollama_cloud` 统一支持及回归修复（PR `#7114` / `#9274`）、
  OpenAI 自动重置卡触发窗口选择（PR `#7924`，仅作用于母账号自动重置卡配置，不改变 MILE 个人周期规则）、
  GLM 5.4 / MiniMax M4 计费与思考强度修复（PR `#9264` / `#9295`）、过期支付单恢复（PR `#9258`）。

## 数据库迁移审查与发布通道升级

- **新增迁移**：`backend/migrations/243_ollama_cloud_channel_monitor_provider.sql`
  - 仅在 `channel_monitors` 与 `channel_monitor_request_templates` 的 `provider` CHECK 约束中追加 `'ollama_cloud'`。
  - 带 `pg_get_constraintdef` 幂等守卫、零 DML、存量数据超集兼容，**支持纯二进制回退**（回退时严禁覆盖数据库）。
  - 文件 LF SHA256：`71bbc7247112b678a35bfd10b21cbbe8f1e28bfd5053ebe9d723f268fc312a9e`；
    PostgreSQL `schema_migrations.checksum`（TrimSpace LF SHA256）：
    `6d5c11e66f256cda8bd9faa0ae57cf30f06f62beb9341490a54e81e93c81cf5c`。
- **发布通道契约升级**（提交 `fec5d0d99ee66b5fc2d347d4ba072ee2be2f44db`）：
  - `.github/workflows/mile-release-candidate.yml` 在 `manifest.json` 中输出 `migrations` 校验映射。
  - `tools/release_worker.py` 默认维持严格的零迁移策略，新增显式可重复参数
    `--allow-additive-migration FILENAME=DB_CHECKSUM`，校验迁移文件在产物清单中存在且线上实际新增的
    `schema_migrations` 集合与期望校验和完全一致；`tools/tests/test_release_worker.py` 4/4 单测通过。

## 冲突取舍与定制保留

本次合并共解决 **19 处冲突**，全部 MILE Lab 定制完整保留：

- `backend/cmd/server/wire_gen.go`：先初始化 `openAIGatewayHandler`（保留 MILE Lab 注入的 `usageMonitorService`）再将其传入 `ProvideGatewayHandler`。
- `backend/internal/handler/openai_gateway_handler.go`：顺序保留 MILE Lab 实验备用账号守卫与上游 composite 账号池 `previous_response_id` 归属守卫。
- `backend/internal/server/routes/gateway.go`：保留上游 composite 池分发辅助函数，并保留 `compositeTargetPlatformMiddleware` 的 MILE `keyServices` 可变参数。
- `backend/internal/service/gateway_forward.go`：顺序保留 MILE Lab `PrepareCodingRequest` 与上游 `rejectGeminiAccountOnAnthropicChain`。
- `backend/internal/server/api_contract_test.go`：同时保留 MILE `qwen`、`purpose_allowance_policy` 与上游 `ollama_cloud`。
- 平台清单、类型、图标与前后端单测（`platforms_test.go`、`group_handler_platform_test.go`、`channel_service_test.go`、`composite_platform_test.go`、`platform_list_test.go`、`settings.authSourceDefaults.spec.ts`、`CreateAccountModal.spec.ts`、`credentialsBuilder*.ts`、`UserPlatformQuotaModal.spec.ts`、`PlatformIcon.vue`、`platforms.spec.ts`、`types/index.ts`）：完整保留 MILE Lab `qwen` 并接入上游 `ollama_cloud`。
- `frontend/src/utils/keyGroupProviders.ts`：保留 MILE Lab 按 `usage_kind` + `platform` 划分 `coding / codex / grok_build / experiment` 的分类逻辑。

## 验证、远端 CI 与线上核对

- **本地定向验证**（Go 1.27.4）：`go vet` 零告警；`internal/domain`、`internal/quotaudit`、`internal/server`、`internal/server/middleware`、`internal/server/routes`、`migrations`（含 243 迁移测试）、`internal/handler/admin`、`internal/handler`（含 `#9208`/`#9256` WS 续接与生图测试）、`internal/service`（含 `TestOpenAIWS`、`TestOpenAIQuotaAutoReset`、订阅守护）全绿；`tools/tests/test_release_worker.py` 4/4 通过。
- **GitHub Actions 远端 CI**（Run ID **`48704652551`**，分支 `release-candidate/v0.2.28-main-20261211`，源码提交 `fec5d0d99ee66b5fc2d347d4ba072ee2be2f44db`）一次性全绿通过：
  - `frontend-validate`（`03:17:25Z -> 03:21:56Z`）：只读 `lint:check`、`check:i18n`、全量 `vitest`、`vue-tsc -b`、`vite build`（202 项前端资源）通过。
  - `quota-postgres-race`（`03:17:24Z -> 03:22:34Z`，隔离 PostgreSQL 18）：**170 通过、0 跳过、0 失败**（`test_exit=0`）。
  - `package-candidate`（`03:22:37Z -> 03:27:32Z`）：版本 `0.2.28-mile.20261211.rc-fec5d0d99`，程序 SHA256 `02b5a03c5a0038f43541fa1b38f007aa691bf51dd4009023a0865e2e5bf8cd7e`，压缩包 SHA256 `1c8130841116ae8dcf39f6ba8498a7aa155b00a2c3006a244cff2bdc9ade2e36`，325 项迁移哈希 `7a35fbea27a303ba8b225de7be046e0057c905752100cfd820dcd92868a92ccc`。
- **生产发布（`172.104.117.114`，2026-12-11）**：
  - 上一线上基线 SHA256：`10a0eb990f769c981086d5daf47e7a6517d83975f3b4bf38766af49b7a55f4d4`
  - 当前线上程序 SHA256：`02b5a03c5a0038f43541fa1b38f007aa691bf51dd4009023a0865e2e5bf8cd7e`
  - 发布目录：`/opt/sub2api/releases/0.2.28-mile.20261211.rc-fec5d0d99-fec5d0d9`
  - 备份目录：`/opt/sub2api/backups/before-0.2.28-mile.20261211.rc-fec5d0d99-fec5d0d9-20261211T032943003989Z`
  - 数据库全量备份：`database.dump` **110,277,160** 字节，SHA256 `e59347ebb9e9a6793906138d4fa39a6e41e9a96d0bd29b3d296010f4d33837a5`
  - 切换前后持久数据核对（`as_of = 2026-12-11T03:30:21.804746+00:00`，`finished_at = 2026-12-11T03:32:11.421650+00:00`）：
    - 迁移精确递增 **`324 -> 325`**（仅新增 `243_ollama_cloud_channel_monitor_provider.sql`，校验和完全匹配）。
    - Codex / Grok 保持双 **`shadow`**；冻结 Compose 与环境变量哈希一致；`app_healthy=true`、`memslides_healthy=true`、剩余空间 13.37 GB。
    - 不可变审计与业务账本零损保留：7 条已确认重置事件、1 条容量事件、2 条对账 / 31 条冲正、24 条个人锚点、6 条个人重置（51,000 条关联请求）、127,601 条 `coding_quota_requests`、124,687 条预留、498,561 条预留事件、124,506 条订阅计费任务、56,452 条 `experiment_quota_charges`、19,033 条实验尝试、42,984 条实验结算事件、32 个 Key、16 个分组、2 条统一编程路由。
  - 公网与端到端验收：
    - `verify_public_manifest.py`：**205/205** 公网资源哈希一致、0 失败；`/api/v1/settings/public` 返回 `version: 0.2.28-mile.20261211.rc-fec5d0d99`。
    - 工作室深链重定向（`303`）、`native-status`、票据换取（`303` + `Set-Cookie`）全部通过。
    - Usage Monitor 母账号实时正常：Codex `#5` `33.0000%`、Grok `#14` `supergrok_plus` `1.0000%`，两者 `subscription_alert` 与 `meter_anomaly` 均为 `null`；Grok `#14` 近 7 日只读异常预览 `0` 异常；未确认 `resync-subscription` / `quota-audit/apply` 均返回 `400`。

## 回退说明（零数据覆盖）

迁移 `243` 仅为 `channel_monitors` / `channel_monitor_request_templates` 的 `provider` CHECK 约束超集扩展，向后兼容旧二进制。如需回退仅替换二进制回 `/opt/sub2api/releases/0.2.27-mile.20261204.rc-a7ef2931e-a7ef2931`（SHA256 `10a0eb99...`）并重启容器，**严禁用旧 `database.dump` 覆盖生产数据库**。
