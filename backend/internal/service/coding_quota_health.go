package service

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"time"
)

const (
	codingHealthInterval       = time.Minute
	codingHealthCooldown       = 6 * time.Hour
	codingHealthPendingAge     = 10 * time.Minute
	codingHealthStaleAge       = time.Hour // Parents are normally probed every ten minutes.
	codingHealthUnresolvedSpan = 24 * time.Hour
	codingHealthUnresolvedMin  = 10
)

type CodingQuotaHealthQuery struct {
	PendingBefore, UnresolvedSince, ObservedBefore time.Time
}

type CodingStaleMeter struct {
	AccountID     int64
	Name, Purpose string
	ObservedAt    time.Time
}

// CodingQuotaHealth counts work that should have finished without an operator.
type CodingQuotaHealth struct {
	OverdueTasks, MaxAttempts, FailedTasks, Unresolved int
	OldestTask                                         time.Time
	StaleMeters                                        []CodingStaleMeter
}

type CodingQuotaHealthReader interface {
	ReadCodingQuotaHealth(context.Context, CodingQuotaHealthQuery) (CodingQuotaHealth, error)
}

// CodingQuotaHealthNotifier emails administrators; alerts are always logged too.
type CodingQuotaHealthNotifier interface {
	NotifyCodingQuotaHealth(ctx context.Context, problems []string)
}

// checkCodingHealth only observes. It never retries, settles or releases work,
// so an alert cannot change who owes points. Called by the single worker loop.
func (s *OfficialPointService) checkCodingHealth(ctx context.Context, now time.Time) {
	reader, ok := s.store.(CodingQuotaHealthReader)
	if !ok || now.Sub(s.healthCheckedAt) < codingHealthInterval {
		return
	}
	s.healthCheckedAt = now
	health, err := reader.ReadCodingQuotaHealth(ctx, CodingQuotaHealthQuery{
		PendingBefore:   now.Add(-codingHealthPendingAge),
		UnresolvedSince: now.Add(-codingHealthUnresolvedSpan),
		ObservedBefore:  now.Add(-codingHealthStaleAge),
	})
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("coding_quota_health_read_failed", "error", err)
		}
		return
	}
	problems := s.newCodingHealthProblems(health, now)
	if len(problems) == 0 {
		return
	}
	slog.Error("coding_quota_health_alert", "problems", problems)
	notifier, ok := s.notifier.(CodingQuotaHealthNotifier)
	if !ok {
		return
	}
	go func() {
		alertCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		notifier.NotifyCodingQuotaHealth(alertCtx, problems)
	}()
}

// newCodingHealthProblems suppresses repeats: each ongoing condition is reported
// at most once per cooldown. Failed tasks stay in the table for audit, so they
// are reported only when their number grows.
func (s *OfficialPointService) newCodingHealthProblems(v CodingQuotaHealth, now time.Time) []string {
	if s.healthAlertedAt == nil {
		s.healthAlertedAt = map[string]time.Time{}
	}
	var out []string
	add := func(key, text string) {
		if last, seen := s.healthAlertedAt[key]; seen && now.Sub(last) < codingHealthCooldown {
			return
		}
		s.healthAlertedAt[key] = now
		out = append(out, text)
	}
	if v.OverdueTasks > 0 {
		add("pending", fmt.Sprintf("%d 条额度结算任务超过 %d 分钟仍未入账，最早创建于 %s，最多已重试 %d 次。",
			v.OverdueTasks, int(codingHealthPendingAge.Minutes()), v.OldestTask.UTC().Format(time.RFC3339), v.MaxAttempts))
	}
	if v.FailedTasks > s.healthFailedTasks {
		out = append(out, fmt.Sprintf("额度结算失败任务增至 %d 条（此前已提醒 %d 条），系统不会再自动重试，需要人工核对。",
			v.FailedTasks, s.healthFailedTasks))
	}
	s.healthFailedTasks = v.FailedTasks
	if v.Unresolved >= codingHealthUnresolvedMin {
		add("unresolved", fmt.Sprintf("最近 24 小时有 %d 条请求的额度预留无法确认结果（提醒阈值 %d 条）。",
			v.Unresolved, codingHealthUnresolvedMin))
	}
	for _, m := range v.StaleMeters {
		add(fmt.Sprintf("stale:%d", m.AccountID), fmt.Sprintf("母账号 %s（#%d，%s）的官方用量读数自 %s 起未更新，期间的消耗无法准确折算。",
			m.Name, m.AccountID, m.Purpose, m.ObservedAt.UTC().Format(time.RFC3339)))
	}
	return out
}

// NotifyCodingQuotaHealth reuses the account quota alert switch and recipients.
func (s *BalanceNotifyService) NotifyCodingQuotaHealth(ctx context.Context, problems []string) {
	if s == nil || s.emailService == nil || s.settingRepo == nil || len(problems) == 0 || !s.isAccountQuotaNotifyEnabled(ctx) {
		return
	}
	subject := fmt.Sprintf("[%s] 额度结算链路告警 / Quota pipeline alert", s.getSiteName(ctx))
	body := codingHealthEmailBody(problems)
	for _, email := range s.getAccountQuotaNotifyEmails(ctx) {
		if err := s.emailService.SendEmail(ctx, email, subject, body); err != nil {
			slog.Warn("coding_quota_health_email_failed", "error", err)
		}
	}
}

func codingHealthEmailBody(problems []string) string {
	var items strings.Builder
	for _, problem := range problems {
		_, _ = items.WriteString("<li>" + html.EscapeString(problem) + "</li>")
	}
	return `<!DOCTYPE html><html><head><meta charset="UTF-8"></head><body style="font-family:sans-serif;line-height:1.7;color:#111">
<h2>额度结算链路需要检查</h2><ul>` + items.String() + `</ul>
<p>请在管理后台「用量监控」核对。此告警只提醒，不会改动账本、扣点或个人周期；同一问题持续存在时最多每 6 小时提醒一次。</p></body></html>`
}
