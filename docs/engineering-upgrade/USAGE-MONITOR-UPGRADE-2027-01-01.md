# 用量监控升级与上游 v0.2.34 部署记录

日期为 2027-01-01。此次从 MILE 合并基线 `0ad4c871eb01c17927892fc1c49a2bbe83b73879` 合并 `origin/main` 的固定提交 `3fee6b9a2a942cf9af58c57712649ec4821e2df6`，合并提交为 `f372a92d8`。应用候选提交为 `bd5e87a07613c8132328666a92caf84e8d0de15f`，对应上游版本 `v0.2.34`。

## 变更范围

- 管理员用量监控读取只使用持久化快照，不在页面请求中同步探测 Grok。后台同步和管理员手动重同步仍保留。
- 监控内部数据库读取并行化，增加 10 秒只读缓存和 singleflight。调整、重置、重同步及审计相关写操作会失效缓存。
- 前端自动刷新改为 30 秒并禁止慢请求重叠。最近请求、审计和账号明细按需展开，顶部增加管理员身份、用户数和订阅账号数摘要。
- 保留额度周期、原始请求账本、纠正和容量审计、预留、计费任务、异步任务以及 Codex/Grok `shadow` 状态。
- 上游新增 `255_recreate_ops_alert_silences.sql`，只创建运维告警静默表和索引。迁移总数由 329 增至 330。

## 验证

- GitHub Actions run `53190953424` 成功。前端验证、类型检查、只读 lint、生产构建和隔离 PostgreSQL 额度竞态均通过。额度竞态结果为 176 passed、0 skipped、0 failed。
- 不可变 payload SHA256 为 `bd17f5c60a3fef8fc10c96d2b6e30c369c03b609ba8f31e78e056441179a4a5a`。解压程序 SHA256 为 `519d4aa673f583f7449b9b7b708d37f71bbb56d8aef03923f0b5baab6820897c`。
- 线上公网 `/health` 返回 200，应用和 PostgreSQL 容器为 running，独立 MemSlides `/healthz` 返回 200。线上保留的 Codex/Grok 模式仍为 `shadow`。
- 验证期间已有 `/v1/responses` 请求持续返回 200。管理员监控接口没有使用普通 API key 伪造测试，未提供可用管理员 JWT，因此未执行需要登录态的页面请求头命中核对。

## 发布异常与修正

首次切换使用的发布契约误把迁移文件原始字节 SHA 当成迁移器校验和。迁移器实际使用 `strings.TrimSpace` 后的 SHA。迁移已安全提交，程序校验失败后自动回滚，数据库没有恢复旧副本，也没有删除业务数据。

第二次重试时，数据库已经包含首次提交的迁移，程序再次回滚。原校验器要求本次必须新增迁移，错误地拒绝了合法幂等状态。契约随后改为接受“本次新增且校验正确”或“已存在且校验正确”两种情况，对缺失、错误和额外迁移仍然失败。

第三次使用同一已验证程序和 payload 成功部署，未重新编译或打包。最终发布目录为 `/opt/sub2api/releases/mile-20270101-usage-monitor1`，成功备份为 `/opt/sub2api/backups/before-mile-20270101-usage-monitor1-20270101T210154755764Z`。前两次失败记录和备份均保留。

## 交付工具改进

`tools/upstream_usage_monitor_upgrade.py` 现在明确绑定上游和应用 SHA，校验迁移器规范化 checksum，并支持程序回滚后的安全幂等重试。`tools/release_transfer.py` 接受 GitHub draft asset 当前使用的 `githubusercontent.com` 和 Azure Blob 临时域名，仍限制为 HTTPS 临时资产地址。
