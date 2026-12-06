package services

import (
	"context"
	"fmt"
	"math/big"

	"github.com/verssache/bepsweep/internal/config"
	tgmodels "github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"

	tgbot "github.com/go-telegram/bot"
	tgbotmodels "github.com/go-telegram/bot/models"
	"go.uber.org/zap"
)

// TelegramNotifier implements Notifier on top of the Telegram bot API. Failures
// are logged, never propagated: a missing notification must not stall a
// settlement, which is already committed by the time this runs.
type TelegramNotifier struct {
	bot    *tgbot.Bot
	cfg    *config.Config
	logger *zap.Logger
}

func NewTelegramNotifier(b *tgbot.Bot, cfg *config.Config, logger *zap.Logger) *TelegramNotifier {
	return &TelegramNotifier{bot: b, cfg: cfg, logger: logger}
}

func (n *TelegramNotifier) send(ctx context.Context, chatID int64, text string) error {
	isDisabled := true
	_, err := n.bot.SendMessage(ctx, &tgbot.SendMessageParams{
		ChatID:             chatID,
		Text:               text,
		ParseMode:          tgbotmodels.ParseModeHTML,
		LinkPreviewOptions: &tgbotmodels.LinkPreviewOptions{IsDisabled: &isDisabled},
	})
	return err
}

// DepositDetected tells the user a payment is on the chain, pending
// confirmations. Sub-minimum deposits are flagged so the user can act.
func (n *TelegramNotifier) DepositDetected(ctx context.Context, d *tgmodels.Deposit, invoice *tgmodels.Invoice, minDepositWei *big.Int) (int, error) {
	text := fmt.Sprintf("💰 <b>Deposit detected</b>\n\n<b>Amount:</b> %s USDT\n<b>Status:</b> confirming…",
		money.FormatFull(d.AmountWei))
	if invoice != nil {
		text += fmt.Sprintf("\n<b>Invoice:</b> #%d", invoice.ID)
	}
	if minDepositWei != nil && d.AmountWei.Cmp(minDepositWei) < 0 {
		text += fmt.Sprintf("\n\n⚠️ Below the configured minimum (%s USDT). Contact support before spending again.",
			money.FormatFull(minDepositWei))
	}

	isDisabled := true
	resp, err := n.bot.SendMessage(ctx, &tgbot.SendMessageParams{
		ChatID:             d.TelegramID,
		Text:               text,
		ParseMode:          tgbotmodels.ParseModeHTML,
		LinkPreviewOptions: &tgbotmodels.LinkPreviewOptions{IsDisabled: &isDisabled},
	})
	if err != nil {
		return 0, err
	}
	return resp.ID, nil
}

// DepositConfirmed edits the detection message into a final confirmation.
func (n *TelegramNotifier) DepositConfirmed(ctx context.Context, d *tgmodels.Deposit, invoice *tgmodels.Invoice, balanceWei *big.Int) error {
	text := fmt.Sprintf("✅ <b>Deposit confirmed</b>\n\n<b>Amount:</b> %s USDT\n<b>Tx:</b> <a href=\"https://bscscan.com/tx/%s\">view</a>",
		money.FormatFull(d.AmountWei), d.TxHash)
	if invoice != nil {
		text += fmt.Sprintf("\n<b>Invoice:</b> #%d", invoice.ID)
	}
	if balanceWei != nil {
		text += fmt.Sprintf("\n<b>Your balance:</b> %s USDT", money.FormatFull(balanceWei))
	}

	if d.MessageID > 0 {
		isDisabled := true
		if _, err := n.bot.EditMessageText(ctx, &tgbot.EditMessageTextParams{
			ChatID:             d.TelegramID,
			MessageID:          d.MessageID,
			Text:               text,
			ParseMode:          tgbotmodels.ParseModeHTML,
			LinkPreviewOptions: &tgbotmodels.LinkPreviewOptions{IsDisabled: &isDisabled},
		}); err != nil {
			n.logger.Warn("Edit deposit message failed", zap.Int("message", d.MessageID), zap.Error(err))
			return nil
		}
		return nil
	}
	return n.send(ctx, d.TelegramID, text)
}

// InvoicePaid notifies both the payer (when linked) and the log channel.
func (n *TelegramNotifier) InvoicePaid(ctx context.Context, inv *tgmodels.Invoice) error {
	if inv.Status != tgmodels.InvoiceStatusPaid && inv.Status != tgmodels.InvoiceStatusExpired {
		return nil
	}
	icon := "🧾 ✅"
	line := fmt.Sprintf("Invoice #%d fully paid: %s USDT to <code>%s</code>", inv.ID, money.FormatFull(inv.AmountWei), inv.PaymentAddress)
	if inv.Status == tgmodels.InvoiceStatusExpired {
		icon = "🧾 ⌛"
		line = fmt.Sprintf("Invoice #%d expired with %s of %s USDT received", inv.ID, money.FormatFull(inv.ReceivedWei), money.FormatFull(inv.AmountWei))
	}

	if inv.TelegramID > 0 {
		if err := n.send(ctx, inv.TelegramID, fmt.Sprintf("%s\n\n%s", icon, line)); err != nil {
			n.logger.Warn("Invoice notification failed", zap.Error(err))
		}
	}
	if n.cfg.Telegram.LogChannelID != 0 {
		if err := n.send(ctx, n.cfg.Telegram.LogChannelID, icon+" "+line); err != nil {
			n.logger.Warn("Log channel notification failed", zap.Error(err))
		}
	}
	return nil
}

// Alert sends an operator alert to the log channel.
func (n *TelegramNotifier) Alert(ctx context.Context, text string) error {
	if n.cfg.Telegram.LogChannelID == 0 {
		return nil
	}
	return n.send(ctx, n.cfg.Telegram.LogChannelID, "🚨 "+text)
}

var _ Notifier = (*TelegramNotifier)(nil)
