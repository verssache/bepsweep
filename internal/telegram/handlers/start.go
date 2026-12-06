package handlers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/services"
	"github.com/verssache/bepsweep/internal/telegram/keyboards"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"go.uber.org/zap"
)

// Handlers renders payment state into chat messages. Every method is safe to
// call with a nil optional dependency: unavailable features degrade to a message,
// never a panic.
type Handlers struct {
	userService     *services.UserService
	walletService   *services.WalletService
	referralService *services.ReferralService
	paymentService  *services.PaymentService
	sweepService    *services.SweepService
	invoiceService  *services.InvoiceService
	apiKeys         *services.APIKeyService
	ledger          *repositories.LedgerRepository
	recon           *services.ReconciliationService
	cfg             *config.Config
	logger          *zap.Logger
	botUsername     string
	keyboards       *keyboards.Keyboards
}

func NewHandlers(
	userService *services.UserService,
	walletService *services.WalletService,
	referralService *services.ReferralService,
	paymentService *services.PaymentService,
	sweepService *services.SweepService,
	invoiceService *services.InvoiceService,
	apiKeys *services.APIKeyService,
	ledger *repositories.LedgerRepository,
	recon *services.ReconciliationService,
	cfg *config.Config,
	logger *zap.Logger,
	keyboards *keyboards.Keyboards,
) *Handlers {
	return &Handlers{
		userService:     userService,
		walletService:   walletService,
		referralService: referralService,
		paymentService:  paymentService,
		sweepService:    sweepService,
		invoiceService:  invoiceService,
		apiKeys:         apiKeys,
		ledger:          ledger,
		recon:           recon,
		cfg:             cfg,
		logger:          logger,
		keyboards:       keyboards,
	}
}

// SetBotUsername records the handle used to build referral links.
func (h *Handlers) SetBotUsername(username string) { h.botUsername = username }

// HandleStart registers the user and guarantees a wallet exists, even if a
// previous attempt failed after registration.
func (h *Handlers) HandleStart(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil {
		return
	}

	from := update.Message.From
	var referralCode string
	if text := update.Message.Text; strings.HasPrefix(text, "/start ") {
		referralCode = strings.TrimSpace(strings.TrimPrefix(text, "/start "))
	}

	user, isNew, err := h.userService.Register(ctx, from.ID, from.Username, from.FirstName, from.LastName)
	if err != nil {
		h.logger.Error("Register failed", zap.Int64("telegram_id", from.ID), zap.Error(err))
		h.sendError(ctx, b, update.Message.Chat.ID, "Could not create your account. Please try again.")
		return
	}

	// Always ensure the wallet exists: a registration that raced a wallet
	// failure must self-heal on the next /start.
	if _, err := h.walletService.EnsureUserWallet(ctx, from.ID, user.WalletIndex); err != nil {
		h.logger.Error("Ensure wallet failed", zap.Int64("telegram_id", from.ID), zap.Error(err))
		h.sendError(ctx, b, update.Message.Chat.ID, "Could not create your deposit address. Please try again.")
		return
	}

	if isNew && referralCode != "" {
		if _, err := h.referralService.ProcessReferral(ctx, from.ID, referralCode); err != nil {
			h.logger.Warn("Referral skipped", zap.Int64("telegram_id", from.ID), zap.Error(err))
		}
	}

	channelURL := "https://t.me/" + strings.TrimPrefix(h.cfg.Telegram.OfficialChannel, "@")
	text := fmt.Sprintf(`👋 <b>Welcome, %s</b>

This is a non-custodial <b>USDT (BEP-20)</b> payment service on BSC.

• Each account gets a permanent deposit address
• Payments are credited after confirmations
• Referrals pay out once your invitee makes a first deposit

Deposits are detected from the chain itself, so the address shown is always
yours and always credited.`, escapeHTML(from.FirstName))

	if _, err := b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:      update.Message.Chat.ID,
		Text:        text,
		ParseMode:   models.ParseModeHTML,
		ReplyMarkup: h.keyboards.MainMenuKeyboard(channelURL),
	}); err != nil {
		h.logger.Error("Welcome message failed", zap.Error(err))
	}
}

func (h *Handlers) HandleHelp(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil {
		return
	}
	text := `❓ <b>Help</b>

<b>Deposit</b>
1. Open 💳 Wallet and copy your address
2. Send USDT on <b>BNB Smart Chain (BEP-20)</b>
3. Wait for confirmations; your balance updates automatically

<b>Invoices</b>
Merchants can create invoices over the HTTP API. Each invoice gets its own
address, so an amount is never confused between two payments.

<b>Referrals</b>
Share your link. The reward unlocks after your invitee's first deposit clears
the minimum threshold, so empty accounts cannot farm balance.

<b>Important</b>
• Only USDT BEP-20; other tokens sent to a deposit address are not recoverable
• Withdrawals are intentionally not supported in this version

<b>API</b>
<b>Base URL:</b> <code>%s</code>
Use <code>POST /v1/invoices</code> with an API key.`

	addr := h.cfg.API.PublicBaseURL
	if addr == "" {
		addr = "http://localhost" + h.cfg.API.ListenAddr
	}
	text = fmt.Sprintf(text, escapeHTML(addr))

	if _, err := b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:      update.Message.Chat.ID,
		Text:        text,
		ParseMode:   models.ParseModeHTML,
		ReplyMarkup: h.keyboards.BackButton(),
	}); err != nil {
		h.logger.Error("Help message failed", zap.Error(err))
	}
}

func (h *Handlers) sendError(ctx context.Context, b *bot.Bot, chatID int64, message string) {
	_, _ = b.SendMessage(ctx, &bot.SendMessageParams{ChatID: chatID, Text: "❌ " + message})
}

func escapeHTML(text string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return replacer.Replace(text)
}

// helpText is shared by /help and the help callback.
func helpText(apiBase string) string {
	if apiBase == "" {
		apiBase = "http://localhost:8080"
	}
	return `❓ <b>Help</b>

<b>Deposit</b>
1. Open 💳 Wallet and copy your address
2. Send USDT on <b>BNB Smart Chain (BEP-20)</b>
3. Wait for confirmations; your balance updates automatically

<b>Invoices</b>
Every invoice gets a dedicated address, so amounts never collide.

<b>Referrals</b>
Rewards vest after your invitee's first qualifying deposit.

<b>Important</b>
• Only USDT BEP-20; other tokens are not recoverable
• Withdrawals are intentionally not supported in this version

<b>API</b>
<code>` + escapeHTML(apiBase) + `</code>`
}

// formatTimeAgo renders a compact relative time.
func formatTimeAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
