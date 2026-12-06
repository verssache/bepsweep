// Package telegram adapts the payment core to a Telegram chat surface.
//
// It is one client of the domain, not the product: the HTTP API and the chain
// ingest run without it, and every decision that touches money lives in
// internal/services. This package only renders state and forwards intent.
package telegram

import (
	"context"
	"time"

	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/telegram/handlers"

	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"go.uber.org/zap"
)

// Gateway is the long-polling Telegram client.
type Gateway struct {
	api      *tgbot.Bot
	handlers *handlers.Handlers
	cfg      *config.Config
	logger   *zap.Logger
}

// New connects the client and registers every command and callback. A failed
// getMe degrades the UI (no referral username) but never blocks startup.
func New(cfg *config.Config, h *handlers.Handlers, logger *zap.Logger) (*Gateway, error) {
	api, err := tgbot.New(cfg.Telegram.BotToken, tgbot.WithDefaultHandler(func(context.Context, *tgbot.Bot, *models.Update) {}))
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if me, err := api.GetMe(ctx); err != nil {
		logger.Warn("Telegram getMe failed; chat surface will be degraded", zap.Error(err))
	} else {
		h.SetBotUsername(me.Username)
		logger.Info("Telegram surface ready", zap.String("username", me.Username))
	}

	g := &Gateway{api: api, handlers: h, cfg: cfg, logger: logger}
	g.register()
	return g, nil
}

// register wires the command table. Order does not matter; prefixes are not
// ambiguous because each command has a distinct name.
func (g *Gateway) register() {
	commands := []struct {
		command string
		match   tgbot.MatchType
		handler tgbot.HandlerFunc
	}{
		{"/start", tgbot.MatchTypePrefix, g.handlers.HandleStart},
		{"/help", tgbot.MatchTypeExact, g.handlers.HandleHelp},
		{"/admin", tgbot.MatchTypeExact, g.handlers.HandleAdmin},
		{"/stats", tgbot.MatchTypeExact, g.handlers.HandleStats},
		{"/broadcast", tgbot.MatchTypePrefix, g.handlers.HandleBroadcast},
		{"/collect", tgbot.MatchTypeExact, g.handlers.HandleCollect},
		{"/reconcile", tgbot.MatchTypeExact, g.handlers.HandleReconcileCommand},
	}
	for _, c := range commands {
		g.api.RegisterHandler(tgbot.HandlerTypeMessageText, c.command, c.match, c.handler)
	}
	g.api.RegisterHandler(tgbot.HandlerTypeCallbackQueryData, "", tgbot.MatchTypePrefix, g.handlers.HandleCallback)
}

// Run polls until ctx is cancelled.
func (g *Gateway) Run(ctx context.Context) error {
	g.logger.Info("Telegram surface polling")
	g.api.Start(ctx)
	return nil
}

// API exposes the underlying client to the notifier.
func (g *Gateway) API() *tgbot.Bot { return g.api }
