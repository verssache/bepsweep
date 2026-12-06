package handlers

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	tgmodels "github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"
	"github.com/verssache/bepsweep/internal/telegram/keyboards"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"go.uber.org/zap"
)

// HandleCallback routes inline keyboard actions to the relevant view.
func (h *Handlers) HandleCallback(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.CallbackQuery == nil {
		return
	}
	callback := update.CallbackQuery
	telegramID := callback.From.ID
	isAdmin := h.cfg.IsAdmin(telegramID)

	switch callback.Data {
	case keyboards.CallbackWallet:
		h.handleWallet(ctx, b, callback, telegramID)
	case keyboards.CallbackBalance:
		h.handleBalance(ctx, b, callback, telegramID)
	case keyboards.CallbackReferral:
		h.handleReferral(ctx, b, callback, telegramID)
	case keyboards.CallbackHelp:
		h.handleHelp(ctx, b, callback)
	case keyboards.CallbackBack:
		h.handleBack(ctx, b, callback)
	case "tx_history":
		h.handleHistory(ctx, b, callback, telegramID)
	case "invoice_list":
		h.handleInvoiceList(ctx, b, callback, telegramID)
	case "copy_address":
		h.handleCopyAddress(ctx, b, callback, telegramID)
	case "admin_stats":
		if isAdmin {
			h.HandleStats(ctx, b, &models.Update{Message: &models.Message{Chat: callback.Message.Message.Chat, From: &callback.From}})
		}
	case "admin_broadcast":
		if isAdmin {
			h.sendError(ctx, b, telegramID, "Use: /broadcast <message>")
		}
	case "admin_collect":
		if isAdmin {
			h.answer(ctx, b, callback, "💰 Starting sweep…")
			h.HandleCollect(ctx, b, &models.Update{Message: &models.Message{Chat: callback.Message.Message.Chat, From: &callback.From}})
		}
	case "admin_toggle_schedule":
		if isAdmin {
			h.HandleToggleSchedule(ctx, b, callback)
		}
	case "admin_create2_status":
		if isAdmin {
			h.HandleCreate2Status(ctx, b, callback)
		}
	case "admin_reconcile":
		if isAdmin {
			h.HandleReconcile(ctx, b, callback)
		}
	default:
		h.logger.Debug("Unknown callback", zap.String("data", callback.Data))
	}
}

func (h *Handlers) handleWallet(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery, telegramID int64) {
	h.answer(ctx, b, callback, "")
	user, err := h.userService.GetByTelegramID(ctx, telegramID)
	if err != nil {
		h.editError(ctx, b, callback, "Could not load your account.")
		return
	}
	wallet, err := h.walletService.EnsureUserWallet(ctx, telegramID, user.WalletIndex)
	if err != nil {
		h.editError(ctx, b, callback, "Could not load your deposit address.")
		return
	}

	text := fmt.Sprintf(`💳 <b>Your Deposit Address</b>

<b>Network:</b> BNB Smart Chain
<b>Token:</b> USDT (BEP-20)

<code>%s</code>

<i>Send only USDT on BEP-20. Wrong tokens or other networks cannot be recovered.</i>`, wallet.Address)

	h.edit(ctx, b, callback, text, h.keyboards.WalletKeyboard(wallet.Address))
}

func (h *Handlers) handleBalance(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery, telegramID int64) {
	h.answer(ctx, b, callback, "")
	user, err := h.userService.GetByTelegramID(ctx, telegramID)
	if err != nil {
		h.editError(ctx, b, callback, "Could not load your balance.")
		return
	}

	text := fmt.Sprintf("💰 <b>Your Balance</b>\n\n<b>USDT:</b> %s", money.FormatFull(user.BalanceWei))

	deposits, err := h.paymentService.ListUserDeposits(ctx, telegramID, 3)
	if err != nil {
		h.logger.Warn("List deposits failed", zap.Error(err))
	}
	var pending *moneyLine
	for _, d := range deposits {
		if d.Status != tgmodels.TransferStatusDetected {
			continue
		}
		if pending == nil {
			pending = &moneyLine{}
		}
		pending.add(d.AmountWei)
	}
	if pending != nil && pending.v.Sign() > 0 {
		text += fmt.Sprintf("\n<b>Pending:</b> <i>+%s (confirming)</i>", money.FormatFull(pending.v))
	}

	if len(deposits) > 0 {
		text += "\n\n<b>Recent deposits:</b>\n"
		for _, d := range deposits {
			mark := "⏳"
			if d.Status == tgmodels.TransferStatusCredited {
				mark = "✅"
			} else if d.Status == tgmodels.TransferStatusDropped {
				mark = "↩️"
			}
			text += fmt.Sprintf("%s +%s — %s\n", mark, money.FormatFull(d.AmountWei), formatTimeAgo(d.CreatedAt))
		}
	}

	h.edit(ctx, b, callback, text, h.keyboards.BalanceKeyboard())
}

func (h *Handlers) handleHistory(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery, telegramID int64) {
	h.answer(ctx, b, callback, "")
	entries, err := h.ledger.RecentEntries(ctx, telegramID, 15)
	if err != nil {
		h.editError(ctx, b, callback, "Could not load history.")
		return
	}
	if len(entries) == 0 {
		h.edit(ctx, b, callback, "📜 <b>History</b>\n\n<i>No movements yet.</i>", h.keyboards.BackButton())
		return
	}

	var sb strings.Builder
	sb.WriteString("📜 <b>Balance History</b>\n\n")
	for _, e := range entries {
		sign := "+"
		if e.DeltaWei.Sign() < 0 {
			sign = ""
		}
		sb.WriteString(fmt.Sprintf("%s%s <i>(%s)</i> — %s\n",
			sign, money.FormatFull(e.DeltaWei), e.Kind, formatTimeAgo(e.CreatedAt)))
	}
	h.edit(ctx, b, callback, sb.String(), h.keyboards.BackButton())
}

func (h *Handlers) handleInvoiceList(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery, telegramID int64) {
	h.answer(ctx, b, callback, "")
	invoices, err := h.invoiceService.ListUserInvoices(ctx, telegramID, 10)
	if err != nil {
		h.editError(ctx, b, callback, "Could not load invoices.")
		return
	}
	if len(invoices) == 0 {
		h.edit(ctx, b, callback, "🧾 <b>Invoices</b>\n\n<i>No invoices yet.</i>", h.keyboards.BackButton())
		return
	}

	var sb strings.Builder
	sb.WriteString("🧾 <b>Invoices</b>\n\n")
	for _, inv := range invoices {
		icon := "⏳"
		switch inv.Status {
		case tgmodels.InvoiceStatusPaid:
			icon = "✅"
		case tgmodels.InvoiceStatusExpired:
			icon = "⌛"
		case tgmodels.InvoiceStatusCancelled:
			icon = "❌"
		}
		sb.WriteString(fmt.Sprintf("%s #%d %s / %s\n<code>%s</code>\n\n",
			icon, inv.ID, money.FormatFull(inv.ReceivedWei), money.FormatFull(inv.AmountWei), inv.PaymentAddress))
	}
	h.edit(ctx, b, callback, sb.String(), h.keyboards.BackButton())
}

func (h *Handlers) handleReferral(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery, telegramID int64) {
	h.answer(ctx, b, callback, "")
	user, err := h.userService.GetByTelegramID(ctx, telegramID)
	if err != nil {
		h.editError(ctx, b, callback, "Could not load your referral info.")
		return
	}
	invited, earned, err := h.referralService.GetReferralStats(ctx, telegramID)
	if err != nil {
		h.logger.Warn("Referral stats failed", zap.Error(err))
	}

	link := fmt.Sprintf("https://t.me/%s?start=%s", h.botUsername, user.ReferralCode)
	text := fmt.Sprintf(`👥 <b>Referral Program</b>

Reward: <b>%s USDT</b> per invitee, paid after their first deposit of at least %s USDT.

<b>Your link</b>
<code>%s</code>

<b>Code:</b> <code>%s</code>

📊 Invited: %d
💵 Earned: %s`,
		money.FormatFull(h.cfg.Referral.RewardWei),
		money.FormatFull(h.cfg.Referral.VestMinDepositWei),
		link,
		user.ReferralCode,
		invited,
		money.FormatFull(earned),
	)
	h.edit(ctx, b, callback, text, h.keyboards.ReferralKeyboard())
}

func (h *Handlers) handleHelp(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery) {
	h.answer(ctx, b, callback, "")
	h.edit(ctx, b, callback, helpText(h.cfg.API.PublicBaseURL), h.keyboards.BackButton())
}

func (h *Handlers) handleBack(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery) {
	h.answer(ctx, b, callback, "")
	channelURL := "https://t.me/" + strings.TrimPrefix(h.cfg.Telegram.OfficialChannel, "@")
	text := fmt.Sprintf("👋 <b>Welcome back, %s</b>\n\nChoose an option below.", escapeHTML(callback.From.FirstName))
	h.edit(ctx, b, callback, text, h.keyboards.MainMenuKeyboard(channelURL))
}

func (h *Handlers) handleCopyAddress(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery, telegramID int64) {
	user, err := h.userService.GetByTelegramID(ctx, telegramID)
	if err != nil {
		h.answer(ctx, b, callback, "❌ Could not load address")
		return
	}
	wallet, err := h.walletService.EnsureUserWallet(ctx, telegramID, user.WalletIndex)
	if err != nil {
		h.answer(ctx, b, callback, "❌ Could not load address")
		return
	}
	h.answer(ctx, b, callback, "✅ Address ready")
	_, _ = b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:    callback.Message.Message.Chat.ID,
		Text:      fmt.Sprintf("<code>%s</code>", wallet.Address),
		ParseMode: models.ParseModeHTML,
	})
}

// ---- helpers ----

func (h *Handlers) answer(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery, text string) {
	_, _ = b.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{
		CallbackQueryID: callback.ID,
		Text:            text,
	})
}

func (h *Handlers) edit(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery, text string, kb *models.InlineKeyboardMarkup) {
	_, err := b.EditMessageText(ctx, &bot.EditMessageTextParams{
		ChatID:      callback.Message.Message.Chat.ID,
		MessageID:   callback.Message.Message.ID,
		Text:        text,
		ParseMode:   models.ParseModeHTML,
		ReplyMarkup: kb,
	})
	if err != nil {
		h.logger.Warn("Edit message failed", zap.Error(err))
	}
}

func (h *Handlers) editError(ctx context.Context, b *bot.Bot, callback *models.CallbackQuery, message string) {
	h.edit(ctx, b, callback, "❌ "+message, h.keyboards.BackButton())
}

type moneyLine struct{ v *big.Int }

func (m *moneyLine) add(amount *big.Int) {
	if m.v == nil {
		m.v = money.Zero()
	}
	m.v.Add(m.v, amount)
}
