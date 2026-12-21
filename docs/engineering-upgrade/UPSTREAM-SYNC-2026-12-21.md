# v0.2.30 主线合并与远端 CI 发布

2026-12-21 将上游 `Wei-Shaw/sub2api` `main`（`v0.2.29` / `v0.2.30` 及后续提交）的固定提交
`dfbcf17e2a8eeb78e6b62852985aa712e0369c43` 合入 MILE Lab 正式分支基线
`5c28732dd25414f8de124049f3bf46fd413a957e`。真实双父合并提交为
`bcdd650a5ad3226cf654df4cb83a4b3e4f44ec4d`（保留完整双父历史，共纳入 **170** 个上游提交，
涉及 **410** 个合并文件，**0 条新增数据库迁移**，**0 处 Ent schema 变更**），并追加 1 个
合并适配修复提交 `b05fec5c2f9be400c8693103f84c47e97794f78e`（共涉及 412 个文件）。
上一上游基线为 `v0.2.28+3`（`741c287a78c0d70dbfeaed0c7d2ee7a84f962495`），详见
[12 月 11 日记录](UPSTREAM-SYNC-2026-12-11.md)。

## 纳入的主要上游升级

- **进程级零依赖蓝绿热升级与无损重载**（PR `#9589`、`0c20671e4`、`a9cdbe4ee`、`fac3daad9`）：
  内置 Unix supervisor 进程、READY 同步与 WebSocket 会话排空（`internal/server/graceful`、`internal/server/drain`），
  同时保留 MILE Lab 的 `requestdrain` 停机排空与 `SUB2API_SHUTDOWN_GRACE_SECONDS` 计费交接保护。
- **服务端 `video_read` 桥接与内存 MP4 暂存**（`73c3168ec`、`28ea73e22`、`9e72149cb`、`6a6a9d2ee` 等）：
  支持可选内存 MP4 暂存、Responses 服务端 `video_read` 桥接、动态 MCP `video_understanding` 预检、
  混合号池无损切号、账号/渠道开关 UI 与多轮在途预留。
- **Grok 与 OpenAI OAuth 稳定性修复**：
  Grok reasoning 空项与 summary 数组修复（`30861f26a`、`aff181087`）；OpenAI OAuth 配额刷新识别
  `token_revoked` 并标记异常（`825886b38`）；GPT-6.2 / 6.3 Astra 定价与 Codex OAuth developer prefix
  修复（`449d86d28`、`c4b72d454`）；转发失败自动回滚临时粘性绑定、仅成功后刷新 TTL（`98f64fe9e`）。
- **风控与模型目录治理**：
  Claude Safeguard 与 `cyber_policy` / 普通 OpenAI 安全审计隔离留证（`4fd88284d`、`ffdfdcc80`、`ffd3e42a2`）；
  模型目录遵守渠道定价限制与分组白名单（`40ec6e966`、`f52293d3e`）；System One / TypeSafe 解耦与
  `extra.allowed_models`（`13cf8bfc4`、`a982aba13`）；SearchApi 联网搜索模拟供应商（`95b30750b`）。
- **前端与管理端修复**：
  设置页安全开关仅在修改时提交（`a460bba42`）；Composite Key 导入 CC Switch 客户端选择（`7c8c0d7df`）；
  iOS PWA `manifest.webmanifest`（`f168dfea4`）；Vite preload 失败恢复；Key 用量环卸载清理（`b825f226b`）。

## 数据库迁移审查

- **新增迁移**：**0 条**（`backend/migrations` 与 `backend/ent` 均零变更，存量 327 条迁移校验和保持
  `c2bca14a16247631d698e349d39690527720e027f7db06f59812d9c2c6394b4d` 完全不变）。
- **升级策略**：沿用严格零迁移发布通道，不带任何 `--allow-additive-migration` 参数，支持纯二进制回退。

## 冲突取舍与定制保留

本次合并共解决 **13 处文件冲突**，全部 MILE Lab 定制完整保留：

- `backend/cmd/server/main.go`：保留 `reconcile-experiment` 子命令、MILE `OfficialPoints.Start/Stop`、
  `reqDrain := requestdrain.New()`（避免遮蔽上游 `internal/server/drain` 包）及 `SUB2API_SHUTDOWN_GRACE_SECONDS`
  停机排空与 15s 计费交接，同时接入上游 `graceful` 蓝绿热重载与 `drain.WaitWebSocketSessions`，保持 `shutdownServer`
  4 参签名向后兼容上游 `shutdown_test.go`。
- `backend/cmd/server/wire.go` / `wire_gen.go`：同时保留 MILE `OfficialPoints` 与上游 `Lifecycle` 字段和装配。
- `backend/internal/handler/gateway_handler.go`：在 `/v1/models` 与 `/v1/codex/models` 中同时保留 MILE
  `IsUnifiedCodingGroup` / `FilterUnifiedCodingModels` 与上游 `ForcePlatform` / `CodexChannelModelFilter`。
- `backend/internal/handler/openai_gateway_handler.go`：同时保留 MILE `standby`（实验备用账号）与上游 `videoRead`
  能力守卫及 `TryAPIFallback`，复用上游前置的 `WithOpenAIRequestPricingContext` 不重复装配。
- `backend/internal/server/routes/gateway.go`：新增 `compositeTargetPlatformMiddlewareWithOptions`，保留
  `compositeTargetPlatformMiddleware(resolver, keyServices...)` 对单测向后兼容，同时透传 `apiKeyService` 与 `videoReadEnabled`。
- `backend/internal/service/gateway_usage_billing.go`：同时保留 `globalAIQuotaApplied` 费率倍率 1 与上游 `RequestTypeCyberBlocked`。
- `backend/internal/service/openai_cyber_session_block.go`：保留 `findLegacyCyberTranscriptBlock` 兼容旧屏蔽范围，并合入上游
  `GatewayService` 会话屏蔽方法。
- `backend/internal/service/openai_gateway_forward.go`：确保 `PrepareCodingRequest` 位于 `forwardOpenAICodexVideoRead` 之前。
- `backend/internal/service/openai_gateway_response_handling.go`：保留上游 `MarkOpenAIUpstreamSafetyEvent` 与 `!outputStarted`
  守卫，并保留透传 `resp.Header` 供 Grok 诊断采集。
- `backend/internal/pkg/timezone/timezone_test.go`：保留 `TestWeeklyPeriodStart_FromRegistration` 与上游 `TestEmbeddedTZDataImportPresent`。
- `frontend/index.html` / `frontend/src/main.ts`：保留 MILE `theme-init.js`、`/logo.svg?v=mile` 与 `initTheme()`，接入上游
  `manifest.webmanifest` 与 `initVitePreloadErrorRecovery()`。
- **合并适配修复**（提交 `b05fec5c2f9be400c8693103f84c47e97794f78e`）：
  - `backend/internal/service/billing_cache_service.go`：仅在存在实际配额记录或非 sentinel 缓存命中时读取 `QuotaWeekMode`，
    并在 `CheckUserPlatformQuotaEligibilityForRequest` 补齐 `groupHasPurposeWallet(group)` 豁免以与 `CheckBillingEligibility` 同口径。
  - `backend/internal/server/routes/gateway_video_read_test.go`、`backend/internal/handler/composite_pool_attempt_policy_test.go`：
    为上游新增的 `UserPlatformQuotaRepository` 测试 stub 补齐 `QuotaWeekMode` 方法。

## 验证、远端 CI 与线上核对

- **本地全量前端验证**（隔离 worktree）：`pnpm install --frozen-lockfile`、`check:i18n`（3/3）、`vue-tsc -b`、
  只读 `lint:check`、`vitest run`（**430 个测试文件 / 3,623 条用例全部通过**）与 `vite build` 全部通过。
- **GitHub Actions 远端 CI**（Run ID **`50751182376`**，分支 `release-candidate/v0.2.30-upstream-20261221`，源码提交 `b05fec5c2f9be400c8693103f84c47e97794f78e`）全绿通过：
  - `quota-postgres-race`（`07:26:19Z -> 07:28:55Z`，隔离 PostgreSQL 18）：**176 通过、0 跳过、0 失败**（`test_exit=0`）。
  - `frontend-validate`（`07:26:19Z -> 07:31:43Z`）：只读 `lint:check`、`check:i18n`、全量 `test:run`、`vue-tsc -b`、`vite build`（203 项前端资源）全部通过。
  - `package-candidate`（`07:32:04Z -> 07:37:13Z`）：定向 Go `-race -tags unit` 套件（`quotaudit`、`handler/admin`、`t3gateway`、`server`、`server/routes`、`service`）全部通过；产出不可变 Linux/amd64 内嵌产物版本 `0.2.30-mile.20261221.rc-b05fec5c2`，程序 SHA256 `77556209643f920c6d6efd2efe1761ef2ac8548f6c3689f2d933759d9b82e072`（132,714,656 字节），`sub2api.gz` SHA256 `13be6d360653e362f65056ccc39708b30d7bd6970b079851f9956a08efde5209`（41,341,694 字节）。
- **生产发布（`172.104.117.114`，2026-12-21）**：
  - 上一线上基线 SHA256：`a3349c2f3f3bf7ae39a2f3731c81a4829307a2d927bb5d09b84d41403429488a`（基线提交 `5c28732dd25414f8de124049f3bf46fd413a957e`）
  - 当前线上程序 SHA256：`77556209643f920c6d6efd2efe1761ef2ac8548f6c3689f2d933759d9b82e072`
  - 发布目录：`/opt/sub2api/releases/0.2.30-mile.20261221.rc-b05fec5c2-b05fec5c`
  - 备份目录：`/opt/sub2api/backups/before-0.2.30-mile.20261221.rc-b05fec5c2-b05fec5c-20261221T073958681579Z`
  - 数据库全量备份：`database.dump` **159,598,605** 字节，SHA256 `93f64feed36b011ed81b03c58c906399a0d391b2822d8b0530d8d2959b33cfa0`
  - 切换前后持久数据核对（`started_at = 2026-12-21T07:40:58.731149+00:00`，`as_of = 2026-12-21T07:41:20.317690+00:00`，`finished_at = 2026-12-21T07:43:00.683068+00:00`）：
    - 迁移精确保持 **`327 -> 327`**（0 新增）。
    - Codex / Grok 保持双 **`shadow`**；冻结 Compose（`45dade12...`）与环境变量哈希（`7c7a10bb...`）一致；`app_healthy=true`、`memslides_healthy=true`（preflight 通过）、剩余磁盘 9.8 GB。
    - 不可变审计与业务账本零损保留：27 条重置事件、1 条容量事件、2 条对账 / 31 条冲正、165,708 条 `coding_quota_requests`、163,215 条预留、652,328 条预留事件、162,613 条订阅计费任务、0 条异步任务、157,064 条 `experiment_quota_charges`、119,982 条实验尝试、143,591 条实验结算事件、1 条独立分组池（`#19 openai enabled=t`）、34 个活跃 Key、18 个活跃分组、0 个绑定代理的账号 / 0 个活跃代理。
  - 公网验收（`https://sub2api.172.104.117.114.sslip.io`）：
    - `GET /health` 返回 `200 {"status":"ok"}`；`GET /api/v1/settings/public` 返回 `version: 0.2.30-mile.20261221.rc-b05fec5c2`、`site_name: MILE Lab`。
    - `verify_public_manifest.py`：**206/206** 公网资源哈希一致、0 失败；零主动推理调用，线上真实请求正常服务。
    - 线上日志附带观察：上游新增 OAuth 失效检测捕获到账号 `#18` 返回 `401 token_revoked`，属于上游既有 OAuth 令牌失效而非本次升级异常。

## 阶段耗时记录（UTC+8）

- 拉取、预检与冲突解决（13 处冲突 + 敏感定制核对）：`14:42 -> 14:51`（约 9 分钟）
- 本地全量前端校验（含 worktree 依赖安装、i18n、tsc、lint、3,623 条 vitest 与 build）：`14:51 -> 15:06`（15 分钟 30 秒，与首轮 CI 并行）
- 首轮 CI（`50747195752`）+ 定位修复 `QuotaWeekMode` stub 适配：`14:58 -> 15:26`（约 28 分钟）
- 复测全绿 CI（`50751182376`）：`15:26 -> 15:37`（11 分钟 7 秒）
- 服务器同步、拉取 CI 候选包、全量备份、快照核对与原子切换：`15:38 -> 15:43`（约 4 分钟 30 秒，其中 `stage-ci` 9 秒，`apply` 含备份/切换/核对 3 分 6 秒）
- 公网资源 206 项核对与同步记录收尾：`15:43 -> 15:48`（约 5 分钟）

## 回退说明（零数据覆盖）

本轮无任何数据库迁移变更。如需回退仅替换 `/opt/sub2api/bin/sub2api` 为上一版本备份二进制（SHA256 `a3349c2f3f3bf7ae39a2f3731c81a4829307a2d927bb5d09b84d41403429488a`）并重启容器，**严禁用旧 `database.dump` 覆盖生产数据库**。
