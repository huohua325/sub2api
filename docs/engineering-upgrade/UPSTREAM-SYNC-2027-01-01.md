from pathlib import Path
import json
p=Path('docs/engineering-upgrade/upstream-sync.json')
data=json.loads(p.read_text(encoding='utf-8'))
data.update({
  'previous_upstream_commit':'efc24fdc0bc22376cb0c5652960c4637269155b9',
  'upstream_commit':'3fee6b9a2a942cf9af58c57712649ec4821e2df6',
  'upstream_release':'v0.2.34',
  'fork_before_merge':'0ad4c871eb01c17927892fc1c49a2bbe83b73879',
  'merge_commit':'f372a92d8',
  'included_upstream_commits':48,
  'changed_files':935,
  'new_database_migrations':1,
  'record':'docs/engineering-upgrade/UPSTREAM-SYNC-2027-01-01.md'
})
p.write_text(json.dumps(data,ensure_ascii=False,indent=2)+'\n',encoding='utf-8')
PY
@'
# 上游 v0.2.34 合并与用量监控升级记录

日期为 2027-01-01。此次以 MILE `lab/0.2.17` 的 `0ad4c871eb01c17927892fc1c49a2bbe83b73879` 为 fork 基线，合并官方 `origin/main` 固定提交 `3fee6b9a2a942cf9af58c57712649ec4821e2df6`，对应上游版本 `v0.2.34`。合并提交为 `f372a92d8`，共纳入上游 48 条提交。

## 合并取舍

- 保留 MILE 的 `AGENTS.md`、额度账本、个人周期、重置事件、预留与结算任务、API fallback、统一编程、用量监控和审计迁移。上游删除这些定制文件的目标树内容没有被接受。
- 接受上游新增 `backend/migrations/255_recreate_ops_alert_silences.sql`。它只创建运维告警静默表和索引，不删除或覆盖业务数据。合并后迁移文件数量为 330。
- 接受上游的 OpenAI WS failover、通道限制 404、用量导出取消、运维告警、Gemini/Antigravity 兼容以及批量图片按图片数量和分组/通道价格计费修复。批量图片计费属于高风险后端改动，必须在 CI 中执行专项测试后才能作为发布依据。
- Codex/Grok 仍保持 `shadow`。合并、重启和发布不会扩大测试用户或自动切换 `enforce`。

## 用量监控升级

- 管理员监控读取不再在页面请求中调用 Grok `ProbeBilling`。页面读取持久化快照，实时探测继续由后台同步或管理员手动重同步负责，因此不会与真实中转请求争用上游网络。
- 监控内部的官方账号、时间戳、用户、实验分组以及最近窗口/实验计数查询并行执行。
- 增加 10 秒进程内只读快照缓存和 singleflight。缓存只保存监控读模型，写操作成功后显式失效，不触碰额度账本、审计和结算数据。
- 前端自动刷新调整为 30 秒并阻止重叠刷新。最近请求和审计数据改为按需展开加载，账号明细默认收起，管理员用户显示角色徽章，顶部提供管理员身份、用户数和订阅账号数摘要。

## 验证边界

本地前端相关用例 28 项、类型检查和只读 lint 均已通过。由于此 Windows 环境没有 `go.exe`，Go、真实隔离 PostgreSQL 额度竞态、上游批量图片计费和完整生产构建由已启用的 `mile-release-candidate.yml` 在推送后执行。部署前还需要按交付工具完成服务器预检、不可变产物校验、持久数据核对、公网验收和耗时记录。
