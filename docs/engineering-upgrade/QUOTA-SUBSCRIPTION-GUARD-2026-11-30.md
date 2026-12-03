# 母账号订阅降级与异常跳点 4 层永久防护上线记录

2026-11-30 针对 2026-11-29 Grok Build 母账号（`#14`）Ultra \$200 到期降级免费版引发的
`4% -> 100%` 非消费跳点、误扣学员 `+96` 点、`coding_quota_meters` 高水位锁死及旧 OAuth JWT 429
事件，落地 **4 层永久防护机制**（**0 新增数据库迁移**，严格遵循不可改写原始账本与个人 7 天周期约定），
经远端 GitHub Actions CI（Run `46355651976`）全量验证打包后，通过服务端 `mile-release-worker`
直拉切换上线并完成公网与业务接口验收。

## 4 层防护实现摘要

1. **第一层：结算器异常跳点熔断**（`backend/internal/repository/coding_quota_guard.go`、`coding_quota_ledger.go`）
   - 在 `settleCodingIncrement` 摊派前校验 3 类非消费骤跳条件：
     - **A. 标定单价爆炸**（`rate_explosion`）：`delta >= 15` 且存在有效同窗 `points_per_weight` 基线且 `impliedRate > 8 × baselineRate`；
     - **B. 静默空窗跳变**（`idle_gap_spike`）：`delta >= 20`、全部 `pending` 请求结束至少 30 分钟前且中间存在 >= 2 条同值平稳观测；
     - **C. 空窗直达满额**（`empty_saturation_jump`）：`pending == 0`、`delta >= 40` 且 `afterUsed >= 95`。
   - 触发熔断时：不向学员 `pending` 请求摊派异常跳点、将待结算请求转为 `unmetered`（保留原 `estimated_points` 而不误扣 `+96`）、
     保留原有 `points_per_weight` 不被污染，并在 `coding_quota_meters.anomaly_evidence` 写入 `kind = "subscription_spike_guard"`；
     同时 `detectCodingReset` 明确过滤该标记，绝不误触发 Codex 全体异常重置候选事件。
   - 后台对账循环通过 `OfficialPointService.notifyNewMeterAnomalies` 对新触发的熔断去重发送管理员邮件告警。

2. **第二层：订阅降级主动告警与 429 自动刷新令牌**（`backend/internal/service/subscription_guard.go`、`grok_quota_service.go`、`openai_gateway_grok.go`、`grok_oauth_handler.go`）
   - `GrokQuotaService.probeBilling` 与手动令牌刷新同步维护 `accounts.extra.subscription_tier` 与 `subscription_guard`
     连续性状态；监测到已付费档位跌落至免费/X 档位或月度限额归零且周用量达 `100%` 时，复用
     `account_quota_notify_enabled` / `account_quota_notify_emails` 发送告警邮件（6 小时防风暴冷却），
     并在「用量监控」顶部「需要处理」列表与母账号卡片置顶红/橙告警横幅。
   - Grok OAuth 遭遇 HTTP `429` 时通过 `Notify429ForTokenRefresh` 按 15 分钟冷却窗口异步刷新 OAuth JWT；
     若刷新后检测到新付费档位，自动同步 `extra` 并清除临时限流。

3. **第三层：管理员确认「同步新订阅 / 重建基线」**（`parent_subscription_resync.go`、`parent_subscription_handler.go`、`UsageMonitorParents.vue`）
   - 新增 `POST /api/v1/admin/usage-monitor/parents/:id/resync-subscription`（仅管理员，强制 `confirm=true` 与非空原因说明）。
   - 单次操作串联：强制刷新 OAuth 令牌 → 同步 `extra.subscription_tier` 与清空降级告警 → 清除临时限流 →
     探测新套餐实时读数 → 可选调用 `ResetCodingMeterBaseline`（默认开启，重置 `coding_quota_meters`
     游标与 `calibration_started_at = NOW()`、清零旧 `points_per_weight` 与 `anomaly_*`、将旧套餐残留
     `pending` 标记为 `unmetered`，**绝不改写任何历史请求、冲正审计或个人 7 天周期**）。

4. **第四层：半自动「异常扣点只读扫描与追加式冲正」**（`backend/internal/quotaudit/spike.go`、`coding_quota_audit.go`、`UsageMonitorParents.vue`）
   - 新增 `quotaudit.BuildSpike` 与 `BuildForMode`（`recovery` / `spike` / `all`），复用 `same-window-recovery-v1`
     约束与追加式 `coding_quota_reconciliations` / `coding_quota_corrections` 表，以 `spike:<sha256>` 幂等落盘。
   - 新增 `POST /api/v1/admin/usage-monitor/parents/:id/quota-audit/preview`（只读 `RepeatableRead` 扫描，返回 SHA-256 `digest`、
     已冲正条数 `already_corrected_count`、待冲正条数 `pending_entry_count`）与
     `POST /api/v1/admin/usage-monitor/parents/:id/quota-audit/apply`（强制 `confirm=true`、摘要一致与非空说明）。

## 验证与构建证据

- **应用源码提交**：`48f23ad0d3926f4032e56b7ad99277effbd99a38`（含主实现 `da9a2beb0` 与 DB 测试 8 位小数零值修正 `48f23ad0d`）
- **数据库迁移变更**：**0**（324 项原有迁移校验和 `b872112655716111b988e76768245031995a6d30a8bfd34de223ed9569b7e9db` 完全一致）
- **GitHub Actions 远端 CI**（Run ID **`46355651976`**，分支 `release-candidate/v0.2.26-quota-guard-20261130`）全绿通过：
  - `quota-postgres-race`（隔离 PostgreSQL 18 `-race`）：**169 通过、0 跳过、0 失败**（新增 3 项端到端数据库测试：
    `TestCodingQuotaDBSpikeCircuitBreakerProtectsUsersAndRate`、
    `TestCodingQuotaDBResyncMeterBaselineUnblocksNewPlan`、
    `TestCodingQuotaDBSpikeAuditPreviewAndApply`）。
  - `frontend-validate`（只读 `lint:check`、`check:i18n`、全量 `vitest` 含新增 `ParentSubscriptionGuard.spec.ts`、
    `vue-tsc -b`、`vite build`）：全部通过。
  - `package-candidate`（`quotaudit` / `handler/admin` / `service` / `routes` 定向 `-race` 测试 + Linux/amd64 内嵌构建）：
    产物 `sub2api.gz` 40,295,896 字节，解包程序 129,802,400 字节，含 202 项前端资源。

## 线上发布与核对

2026-11-30 13:00–13:03（`05:00:46Z–05:03:05Z`）通过服务端 `mile-release-worker` 直拉制品并经 `release_worker.py apply --approve` 完成切换：

- 运行版本：`0.2.26-mile.20261130.rc-48f23ad0d`
- 程序 SHA256：`7d56ab55cf4fa0ca46b95c0e1b562a900c0224e7da34473f36f52cddf54d2123`
- 备份目录：`/opt/sub2api/backups/before-0.2.26-mile.20261130.rc-48f23ad0d-48f23ad0-20261130T050135290252Z`
- 数据库备份：`database.dump` 81,219,599 字节（`pg_restore --list` 通过），SHA256
  `13887552668b277e75a05c0750c4c5c43b8d05ed167f5148e022b2d1b179b663`
- 同一参考时刻（`as_of = 2026-11-30T05:02:06.479196+00:00`）持久数据核对通过：
  - 迁移保持 **324** 项不变；Codex / Grok 均为 **`shadow`**；冻结 Compose 与环境变量哈希一致。
  - 完整保留 77,286 条订阅账本、2 条对账事件与 31 条冲正分录（含账号 `#14` 的 24 条 `-96.0000` 点记录）、
    74,348 条预留、297,219 条预留事件、74,191 条计费任务、49,093 条实验收费、11,611 条实验尝试与 35,625 条实验结算事件。
- 公网与功能验收：
  - `verify_public_manifest.py` 校验 `https://sub2api.172.104.117.114.sslip.io` 全部 **205 项** 哈希一致，0 失败。
  - Sub2API、MemSlides 与工作室端到端脚本（登录、票据交换、重放 401、深链恢复、登出即时吊销）全部通过。
  - 线上实测新接口（无写副作用）：
    - `GET /api/v1/admin/usage-monitor` 返回账号 `#14` `subscription_tier = "supergrok_plus"`、`subscription_alert = null`、`meter_anomaly = null`。
    - `POST /api/v1/admin/usage-monitor/parents/14/quota-audit/preview`（`days=7, mode="all"`）自动识别出 2026-11-29
      降级跳点事件（`episode_count = 1`、`entry_count = 24`、`total_credit = "96.0000"`），并准确识别
      `already_corrected_count = 24`、`pending_entry_count = 0`（防止重复冲正）。
    - `resync-subscription` 与 `quota-audit/apply` 在 `confirm = false` 时均 fail-closed 返回 HTTP `400 CONFIRMATION_REQUIRED`。

## 2026-12-03 巡检补充修复：对账预览按基线分段与降级假高点排除

2026-12-03 线上巡检确认 Grok `#14`（`supergrok_plus`，`22%`，自 11-30 正常结算 427 笔 / `21.0000` 点，`points_per_weight = 0.2428`）
与 Codex `#5`（12-02 `12:45:55` 官方重置并经管理员确认）实时计费均完全正常，同时发现：当续费重建基线后的新套餐读数（`1% -> 22%`）
与 11-29 降级假高点（`100%`）落在同一官方周结束时间（`2026-12-03 18:36:49`）时，`quotaudit.Build` 的旧同窗回跳逻辑会把续费后的正常爬坡误报为 19 起 `recovery` 重复扣点。

- **修复内容**（源码提交 `bfa435c150ab30b50c9973e3b1ce57ab6935dbf5`，**0 新增数据库迁移**）：
  - `coding_quota_audit.go`（`readCodingAuditSnapshot`）导出 `baseline_boundaries`（合并 `coding_quota_meters.calibration_started_at`
    与 `coding_quota_capacity_events.effective_at`）。
  - `quotaudit/recovery.go` 与 `spike.go` 在跨过基线分段点时重置游标与高水位；`BuildForMode(..., "all")` 额外排除已被 `BuildSpike`
    证伪的非消费跳点平台（直至读数跌离假高点后重启基线），同时保留续费后同段内真实副本回跳的检出能力。
  - 新增单元测试 `TestBuildForModeAllDoesNotFlagPostRenewalTicksAfterDowngradeSpike`、`TestBuildRespectsBaselineBoundariesFromCapacityOrResync`
    及隔离 PG18 竞态测试 `TestCodingQuotaDBAuditIgnoresPostResyncAndCapacityExpansionTicks`。
- **CI 与线上发布核对**：
  - GitHub Actions Run **`47036938966`**（分支 `release-candidate/v0.2.26-quota-audit-segment-20261203`）全绿通过：
    `quota-postgres-race` **170 通过 / 0 跳过 / 0 失败**，`frontend-validate` 与 `package-candidate` 全部通过。
  - 2026-12-03 12:54–12:56（`04:54:52Z–04:55:58Z`）通过 `mile-release-worker` 切换上线：
    - 运行版本：`0.2.26-mile.20261203.rc-bfa435c15`
    - 程序 SHA256：`a15e397449e14ce31ac0b93df94d5410c0ff8d55cce78889ef61cc931e3a485c`
    - 备份目录：`/opt/sub2api/backups/before-0.2.26-mile.20261203.rc-bfa435c15-bfa435c1-20261203T045422845941Z`
    - 数据库备份：`database.dump` 81,660,139 字节，SHA256 `c97874d1e81c53b3d45b94141c9fbe232fea88b56f204a23578f87363400dcc5`
    - 持久数据核对（`as_of = 2026-12-03T04:54:52.711962+00:00`）：324 迁移不变、Codex / Grok 均为 `shadow`、
      77,917 条订阅账本、2 条对账事件与 31 条冲正分录、74,979 条预留、49,284 条实验收费完整保留；公网 205/205 校验通过。
    - 实测账号 `#14` 近 7 天 `quota-audit/preview`（`mode="all"`）：误报彻底消除，准确收敛为 `episode_count = 1`、
      `entry_count = 24`、`already_corrected_count = 24`、`pending_entry_count = 0`、`finding_count = 0`。
