package handlers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/verssache/bepsweep/internal/money"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"go.uber.org/zap"
)

// HandleStats handles /stats.
func (h *Handlers) HandleStats(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil || !h.cfg.IsAdmin(update.Message.From.ID) {
		return
	}
	users, err := h.userService.CountAll(ctx)
	if err != nil {
		h.logger.Warn("Count users failed", zap.Error(err))
	}
	deposits, depositCount, err := h.paymentService.GetDepositStats(ctx)
	if err != nil {
		h.logger.Warn("Deposit stats failed", zap.Error(err))
	}
	lastSweep, totalSwept, err := h.sweepService.GetSweepStats(ctx)
	if err != nil {
		h.logger.Warn("Sweep stats failed", zap.Error(err))
	}

	lastSweepStr := "never"
	if !lastSweep.IsZero() {
		lastSweepStr = lastSweep.Format("2006-01-02 15:04")
	}

	text := fmt.Sprintf(`📊 <b>Statistics</b>

<b>Users:</b> %d

<b>Deposits:</b>
• Credited: %s USDT
• Count: %d

<b>Sweeps:</b>
• Last: %s
• Total: %s USDT

<b>Env:</b> %s`,
		users,
		money.FormatFull(deposits),
		depositCount,
		lastSweepStr,
		money.FormatFull(totalSwept),
		h.cfg.App.Env)

	_, err = b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:    update.Message.Chat.ID,
		Text:      text,
		ParseMode: models.ParseModeHTML,
	})
	if err != nil {
		h.logger.Warn("Send stats failed", zap.Error(err))
	}
}

// HandleBroadcast handles /broadcast <message>.
func (h *Handlers) HandleBroadcast(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil || !h.cfg.IsAdmin(update.Message.From.ID) {
		return
	}
	text := update.Message.Text
	if !strings.HasPrefix(text, "/broadcast ") {
		h.sendError(ctx, b, update.Message.Chat.ID, "Usage: /broadcast <message>")
		return
	}
	message := strings.TrimSpace(strings.TrimPrefix(text, "/broadcast "))
	if message == "" {
		h.sendError(ctx, b, update.Message.Chat.ID, "Message is empty.")
		return
	}

	ids, err := h.userService.GetAllTelegramIDs(ctx)
	if err != nil {
		h.sendError(ctx, b, update.Message.Chat.ID, "Could not load user list.")
		return
	}
	_, _ = b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID: update.Message.Chat.ID,
		Text:   fmt.Sprintf("📣 Broadcasting to %d users…", len(ids)),
	})

	ok, failed := 0, 0
	body := "📢 <b>Announcement</b>\n\n" + escapeHTML(message)
	for _, id := range ids {
		if _, err := b.SendMessage(ctx, &bot.SendMessageParams{ChatID: id, Text: body, ParseMode: models.ParseModeHTML}); err != nil {
			failed++
		} else {
			ok++
		}
		time.Sleep(50 * time.Millisecond)
	}

	_, _ = b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID: update.Message.Chat.ID,
		Text:   fmt.Sprintf("✅ Broadcast finished. Sent: %d, failed: %d", ok, failed),
	})
}

// HandleCollect handles /collect: a manual sweep run.
func (h *Handlers) HandleCollect(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil || !h.cfg.IsAdmin(update.Message.From.ID) {
		return
	}
	chatID := update.Message.Chat.ID
	_, _ = b.SendMessage(ctx, &bot.SendMessageParams{ChatID: chatID, Text: "💰 Starting manual sweep…"})

	go func() {
		sweepCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if err := h.sweepService.ExecuteSweep(sweepCtx, h.cfg.Sweep.MinBalanceWei); err != nil {
			h.logger.Error("Manual sweep failed", zap.Error(err))
			_, _ = b.SendMessage(sweepCtx, &bot.SendMessageParams{ChatID: chatID, Text: "❌ Sweep failed: " + err.Error()})
			return
		}
		_, _ = b.SendMessage(sweepCtx, &bot.SendMessageParams{ChatID: chatID, Text: "✅ Sweep finished."})
	}()
}

// HandleAdmin shows the admin panel.
func (h *Handlers) HandleAdmin(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil || !h.cfg.IsAdmin(update.Message.From.ID) {
		return
	}
	status, err := h.sweepService.GetCreate2Status(ctx)
	if err != nil {
		h.logger.Warn("Create2 status failed", zap.Error(err))
	}
	_, err = b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:      update.Message.Chat.ID,
		Text:        "🔐 <b>Admin Panel</b>",
		ParseMode:   models.ParseModeHTML,
		ReplyMarkup: h.keyboards.AdminKeyboard(status.ScheduleEnabled),
	})
	if err != nil {
		h.logger.Warn("Send admin panel failed", zap.Error(err))
	}
}

// HandleToggleSchedule flips automatic sweeping.
func (h *Handlers) HandleToggleSchedule(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery) {
	status, err := h.sweepService.GetCreate2Status(ctx)
	if err != nil {
		h.answer(ctx, b, callback, "❌ Could not read schedule state")
		return
	}

	enabled := !status.ScheduleEnabled
	if enabled {
		err = h.sweepService.EnableSchedule(ctx)
	} else {
		err = h.sweepService.DisableSchedule(ctx)
	}
	if err != nil {
		h.answer(ctx, b, callback, "❌ Could not change schedule")
		return
	}
	label := "🔴 Schedule disabled (manual only)"
	if enabled {
		label = "🟢 Schedule enabled (" + h.cfg.Sweep.Schedule + ")"
	}
	h.answer(ctx, b, callback, label)
	h.edit(ctx, b, callback, "🔐 <b>Admin Panel</b>", h.keyboards.AdminKeyboard(enabled))
}

// HandleCreate2Status shows factory/operator state.
func (h *Handlers) HandleCreate2Status(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery) {
	status, err := h.sweepService.GetCreate2Status(ctx)
	if err != nil {
		h.answer(ctx, b, callback, "❌ Could not read CREATE2 state")
		return
	}
	text := fmt.Sprintf(`🧩 <b>CREATE2 Status</b>

<b>Enabled:</b> %t
<b>Factory:</b> <code>%s</code>
<b>Collector:</b> <code>%s</code>
<b>Operator:</b> <code>%s</code>
<b>Derivation:</b> <code>%s</code>
<b>Pending sweeps:</b> %d
<b>Schedule:</b> %t`,
		status.Enabled,
		escapeHTML(status.FactoryAddress),
		escapeHTML(status.CollectorAddress),
		escapeHTML(status.OperatorAddress),
		escapeHTML(status.DerivationVersion),
		status.PendingSweeps,
		status.ScheduleEnabled)

	h.answer(ctx, b, callback, "")
	_, err = b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:    callback.Message.Message.Chat.ID,
		Text:      text,
		ParseMode: models.ParseModeHTML,
	})
	if err != nil {
		h.logger.Warn("Send CREATE2 status failed", zap.Error(err))
	}
}

// HandleReconcile runs a liability reconciliation on demand.
func (h *Handlers) HandleReconcile(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery) {
	if h.recon == nil {
		h.answer(ctx, b, callback, "❌ Reconciliation unavailable")
		return
	}
	h.answer(ctx, b, callback, "🧮 Reconciling…")
	run, err := h.recon.Reconcile(ctx)
	chatID := callback.Message.Message.Chat.ID
	if err != nil && run == nil {
		_, _ = b.SendMessage(ctx, &bot.SendMessageParams{ChatID: chatID, Text: "❌ Reconciliation failed: " + err.Error()})
		return
	}

	icon := "✅"
	if !run.Healthy {
		icon = "⚠️"
	}
	text := fmt.Sprintf(`%s <b>Liability Reconciliation</b>

<b>User liability:</b> %s USDT
<b>Collector:</b> %s USDT
<b>Unswept deposit funds:</b> %s USDT
<b>Difference:</b> %s USDT`,
		icon,
		money.FormatFull(run.LiabilityWei),
		money.FormatFull(run.CollectorWei),
		money.FormatFull(run.UnprocessedWei),
		money.FormatFull(run.DifferenceWei))
	_, _ = b.SendMessage(ctx, &bot.SendMessageParams{ChatID: chatID, Text: text, ParseMode: models.ParseModeHTML})
}

// HandleReconcileCommand is the /reconcile entry point for operators.
func (h *Handlers) HandleReconcileCommand(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil || !h.cfg.IsAdmin(update.Message.From.ID) {
		return
	}
	if h.recon == nil {
		h.sendError(ctx, b, update.Message.Chat.ID, "Reconciliation unavailable.")
		return
	}
	run, err := h.recon.Reconcile(ctx)
	if err != nil && run == nil {
		h.sendError(ctx, b, update.Message.Chat.ID, "Reconciliation failed: "+err.Error())
		return
	}
	icon := "✅"
	if !run.Healthy {
		icon = "⚠️"
	}
	text := fmt.Sprintf(`%s <b>Liability Reconciliation</b>

<b>User liability:</b> %s USDT
<b>Collector:</b> %s USDT
<b>Unswept deposit funds:</b> %s USDT
<b>Difference:</b> %s USDT`,
		icon,
		money.FormatFull(run.LiabilityWei),
		money.FormatFull(run.CollectorWei),
		money.FormatFull(run.UnprocessedWei),
		money.FormatFull(run.DifferenceWei))
	_, _ = b.SendMessage(ctx, &bot.SendMessageParams{ChatID: update.Message.Chat.ID, Text: text, ParseMode: models.ParseModeHTML})
}
