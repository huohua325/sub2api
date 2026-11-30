# v0.2.26 合并与远端 CI 自动发布

2026-11-30 将上游 `Wei-Shaw/sub2api` `main`（`v0.2.26` 发布及同步提交）的
`f53641e53c8da5efd959595c1eac696bdc0a3a57` 合入正式分支基线
`14d09f6e3e9529d7ce55b41d922597a5de0e3081`。双亲合并提交为
`2d0b359301aa3ef4b54d3ebfbaec98fd9449111d`（保留完整双亲历史，共纳入 153 个上游提交，
涉及 201 个文件，**0 新增数据库迁移、0 Ent Schema 变更、0 `go.mod` 变更**）。
上一上游基线为 `v0.2.25`（`348997267d756eab5729bb6b78a275a15d18796a`），详见
[11 月 24 日记录](UPSTREAM-SYNC-2026-11-24.md)。

## 冲突取舍与定制保留

本次合并共出现 4 处冲突，逐项核对并解决如下：

- `backend/internal/service/grok_free_quota_gate_test.go`：采用上游无竞态的
  `waitGrokFreeQuotaRefresh`、`clearGrokFreeQuotaTestCache` 与 `repo.snapshot()`。
- `backend/internal/service/openai_upstream_transport_error_test.go`：采用上游
  `upstreamTransportErrorClass` 枚举断言并保留 `transportTestErrorString` 辅助函数。
- `frontend/src/components/auth/PendingOAuthCreateAccountForm.vue`：保留 MILE Lab
  的 `settings.registration_email_allowlist_enabled !== true` 邀请码门禁条件，同时采纳上游
  移除多余 `emailVerifyEnabled` 引用的修复。
- `frontend/src/views/admin/__tests__/AccountsView.sparkShadow.spec.ts`：采纳上游
  `<HelpTooltip>` 对齐样式断言（与合并后的 `AccountsView.vue` 一致）。

自动合并的 `GroupsView.vue`、`AccountsView.vue`、`UsageView.vue`、`openai_gateway_handler.go`、
`admin_service.go` 及 `openai_gateway_chat_completions_raw.go` 经核对完整保留了统一编程专属分组、
额度/实验计费、备用账号隔离及工作室原生网关逻辑。

## 阶段 3 远端通道补齐与验证

- 提交 `730779094` / `da76f79cf` 补齐了远端 CI 与服务端发布工作流契约：
  - `.github/workflows/mile-release-candidate.yml` 改为从 `backend/cmd/server/VERSION`
    动态读取版本号、补充 `pnpm run check:i18n` 与冲突相关 Go `-race` 单测、输出 202 项
    `frontend_files` 校验表，并修复 `gzip.GzipFile(..., mtime=0)` 打包参数。
  - `tools/release_worker.py` 新增 `MigrationFreeCIUpgrade`（继承 `UpstreamV0225Upgrade`），
    在 `release_server.deploy` 中执行完整无迁移 + 持久账本/实验计费核对，同时在制品下载重定向到
    对象存储时剥离跨主机 `Authorization` 头；同步 `tools/tests/test_release_worker.py` 3/3 通过。
  - 修正服务器 `/etc/systemd/system/mile-release-worker.service`（移除 `PrivateTmp=true` 与
    `ProtectHome=true` 对 `docker compose --dry-run` 只读预检的阻塞）并同步全部 Python 依赖至
    `/opt/mile-release-worker/`。
- **GitHub Actions 远端 CI**（Run ID **`46343671418`**，提交 `da76f79cf98838c4978cb0f884419550bf622f67`，
  分支 `release-candidate/v0.2.26-20261130`）全部绿色通过：
  - `quota-postgres-race`（隔离 PostgreSQL 18）：**166 通过、0 跳过、0 失败**（1 分 41 秒）。
  - `frontend-validate`（只读 `lint:check`、`check:i18n`、全量 `vitest`、`vue-tsc -b`、`vite build`）：通过（4 分 10 秒）。
  - `package-candidate`（定向网关/鉴权/上游服务 `-race` 测试 + `GOOS=linux GOARCH=amd64 -tags embed`
    编译 + 不可变制品组装）：通过（5 分 28 秒），产物 `sub2api.gz` 40,244,192 字节，解包程序 129,642,656 字节。

## 线上核对

2026-11-30 11:15:34（`03:15:34Z`）经服务器 `t3workspace` 提报 → `mile-release-worker.service`
直拉 GitHub Actions 制品并预检 → `release_worker.py apply --approve` 完成切换（全程零本地构建、
零本地上传）。

- 运行版本：`0.2.26-mile.20261130.rc-da76f79cf`
- 源码提交：`da76f79cf98838c4978cb0f884419550bf622f67`
- 程序 SHA256：`007db96c569f985b1d533e5cbc2d823b3d05d9e16173cf651109a8dd31f001c6`
- 备份目录：`/opt/sub2api/backups/before-0.2.26-mile.20261130.rc-da76f79cf-da76f79c-20261130T031355154568Z`
- 数据库归档：`database.dump` 81,197,964 字节（`pg_restore --list` 通过），SHA256
  `68bdd9b073f8e9e8ec6d812696ad32ebde3c03952e4f0d171f71bcecf0951e64`
- 同一参考时刻（`as_of = 2026-11-30T03:14:27.625420+00:00`）持久数据完整性核对通过：
  - 数据库迁移保持 **324** 项不变；Codex / Grok 均为 **`shadow`**；冻结 Compose 配置一致。
  - 核对保留 77,285 条订阅账本、74,347 条预留、297,215 条预留事件、74,190 条订阅计费任务、
    49,069 条实验收费、11,587 条实验尝试与 35,601 条实验结算事件。
- 公网与端到端验收：
  - `verify_public_manifest.py` 校验 `https://sub2api.172.104.117.114.sslip.io` 全部 **205 项**
    （202 项前端资源 + `/`、`/health`、`/login`、`/api/v1/settings/public`）哈希一致，0 失败。
  - Sub2API 与 MemSlides 健康，工作室端到端脚本（登录、`native-status`、一次性票据、
    `https://studio.172.104.117.114.sslip.io/_mile/enter`、重放 401、深链恢复、登出即时吊销）全部通过。

## 同步处理：Grok Build milelab（账号 `#14`）降级跳点与新订阅恢复

上线验收期间按平台所有者要求排查了账号 `#14`（`Grok Build milelab`）：

- **根因**：`2026-11-29 18:41:25 +08` Ultra \$200 到期降级免费版，官方 `grok_billing`
  读数在无新请求情况下从 `4%`（`obs 695462`）骤跳至 `100%`（`obs 695584`），导致结算器将
  `+96.0000` 点摊派到 2 小时前（`16:29–16:37`）`user_id=9`（`592827953@qq.com`）的 24 条正常请求
  （`id 77029..77052`），使其 7 日用量飙升至 `101.99 / 30` 点；同时 `coding_quota_meters`
  高水位锁死在 `100%`（且 `points_per_weight` 失真为 `1.9318`），且旧 OAuth JWT 仍缓存旧等级导致 `grok-4.5` 返回 `429`。
- **处理（严格保留原账本不可变）**：
  1. 调用管理接口刷新 Grok OAuth Token 并清除限流：`credentials.subscription_tier` 更新为 `supergrok_plus`，
     `grok-4.5` 探测恢复 `200 OK`（`8300 req / 53,000,000 tokens`）。
  2. 向追加式审计表 `coding_quota_reconciliations`（ID `downgrade-spike:grok-14-2026-11-29T10:41:25Z`）
     与 `coding_quota_corrections` 追加 24 条冲正分录（`-96.0000` 点），`user_id=9` 有效 7 日用量恢复为 `5.9921 / 30`。
  3. 重置 `coding_quota_meters`（`account_id=14`）游标为 `used=0`、`points_per_weight=NULL`、`calibration_started_at=NOW()`
     （保留全部 `coding_quota_observations`），对齐 `extra.subscription_tier = supergrok_plus` 并同步调度缓存。

## 耗时分段（2026-11-30 北京时间）

- 合并冲突解决、定制审计与阶段 3 通道修补：约 19 分钟（10:00–10:19；另含等待 fork Actions 网页启用约 13 分钟，期间完成诊断并禁用上游耗资源的旧 fork CI）
- 首次 CI 运行与 `gzip` 打包修复重跑：Run `46342495149`（10:42–10:52，10 分钟）→ 修复提交 → Run `46343671418`（10:54–11:03，9 分 42 秒，全部绿色）
- 服务端拉取、预检、备份、停机切换与持久数据核对：11:13–11:15（切换窗口约 70 秒，其中零本地上传）
- 公网 205 项校验、工作室 E2E 验收及 Grok `#14` 排查修复：11:15–11:22（约 7 分钟）
