package main

import (
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func provideCodingPoints(settings *service.SettingService, store *repository.UsageMonitorRepository,
	grok *service.GrokQuotaService, codex *service.OpenAIQuotaService,
	openai *service.OpenAIGatewayService, gateway *service.GatewayService,
	user *handler.UserHandler, monitor *service.UsageMonitorService, keys *service.APIKeyService,
	accounts service.AccountRepository, rateLimit *service.RateLimitService,
	grokOAuth *service.GrokOAuthService, openAIOAuth *service.OpenAIOAuthService,
	notifier *service.BalanceNotifyService,
) *service.OfficialPointService {
	points := service.NewOfficialPointService(settings, store, grok)
	points.SetCodexQuota(codex)
	points.SetAlertNotifier(notifier)
	grok.SetAlertNotifier(notifier)
	grok.SetOAuthService(grokOAuth)
	openai.SetCodingPoints(points)
	gateway.SetCodingPoints(points)
	user.SetOfficialPoints(points)
	monitor.SetOfficialPoints(points)
	monitor.SetParentResyncDeps(service.ParentResyncDeps{
		AccountRepo:      accounts,
		RateLimitService: rateLimit,
		GrokOAuth:        grokOAuth,
		OpenAIOAuth:      openAIOAuth,
		GrokQuota:        grok,
		CodexQuota:       codex,
	})
	keys.SetOfficialPoints(points)
	return points
}
