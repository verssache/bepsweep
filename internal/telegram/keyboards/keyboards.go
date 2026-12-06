package keyboards

import (
	"github.com/go-telegram/bot/models"
)

type Keyboards struct{}

func NewKeyboards() *Keyboards {
	return &Keyboards{}
}

const (
	CallbackWallet   = "wallet"
	CallbackBalance  = "balance"
	CallbackReferral = "referral"
	CallbackHelp     = "help"
	CallbackBack     = "back"
)

// MainMenuKeyboard returns the main menu inline keyboard
func (k *Keyboards) MainMenuKeyboard(channelURL string) *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{
			{
				{Text: "💳 Wallet", CallbackData: CallbackWallet},
				{Text: "💰 Balance", CallbackData: CallbackBalance},
			},
			{
				{Text: "👥 Referral", CallbackData: CallbackReferral},
				{Text: "❓ Help", CallbackData: CallbackHelp},
			},
			{
				{Text: "📢 Official Channel", URL: channelURL},
			},
		},
	}
}

// BackButton returns a simple back button keyboard
func (k *Keyboards) BackButton() *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{
			{
				{Text: "« Back to Menu", CallbackData: CallbackBack},
			},
		},
	}
}

// WalletKeyboard returns keyboard for wallet view
func (k *Keyboards) WalletKeyboard(address string) *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{
			{
				{Text: "📋 Copy Address", CallbackData: "copy_address"},
			},
			{
				{Text: "« Back to Menu", CallbackData: CallbackBack},
			},
		},
	}
}

// BalanceKeyboard returns keyboard for balance view
func (k *Keyboards) BalanceKeyboard() *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{
			{
				{Text: "💳 Deposit", CallbackData: CallbackWallet},
				{Text: "📜 History", CallbackData: "tx_history"},
			},
			{
				{Text: "« Back to Menu", CallbackData: CallbackBack},
			},
		},
	}
}

// ReferralKeyboard returns keyboard for referral view
func (k *Keyboards) ReferralKeyboard() *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{
			{
				{Text: "« Back to Menu", CallbackData: CallbackBack},
			},
		},
	}
}

// AdminKeyboard returns keyboard for admin panel
func (k *Keyboards) AdminKeyboard(scheduleEnabled bool) *models.InlineKeyboardMarkup {
	scheduleText := "🔴 Schedule: OFF"
	if scheduleEnabled {
		scheduleText = "🟢 Schedule: ON"
	}

	return &models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{
			{
				{Text: "📊 Statistics", CallbackData: "admin_stats"},
				{Text: "📣 Broadcast", CallbackData: "admin_broadcast"},
			},
			{
				{Text: "💰 Collect", CallbackData: "admin_collect"},
				{Text: "🧩 CREATE2", CallbackData: "admin_create2_status"},
			},
			{
				{Text: scheduleText, CallbackData: "admin_toggle_schedule"},
			},
		},
	}
}

// ConfirmKeyboard returns a confirm/cancel keyboard
func (k *Keyboards) ConfirmKeyboard(confirmData, cancelData string) *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{
			{
				{Text: "✅ Confirm", CallbackData: confirmData},
				{Text: "❌ Cancel", CallbackData: cancelData},
			},
		},
	}
}

// PaginationKeyboard returns pagination buttons
func (k *Keyboards) PaginationKeyboard(currentPage, totalPages int, baseCallback string) *models.InlineKeyboardMarkup {
	var buttons []models.InlineKeyboardButton

	if currentPage > 1 {
		buttons = append(buttons, models.InlineKeyboardButton{
			Text:         "« Prev",
			CallbackData: baseCallback + "_prev",
		})
	}

	if currentPage < totalPages {
		buttons = append(buttons, models.InlineKeyboardButton{
			Text:         "Next »",
			CallbackData: baseCallback + "_next",
		})
	}

	keyboard := [][]models.InlineKeyboardButton{}
	if len(buttons) > 0 {
		keyboard = append(keyboard, buttons)
	}
	keyboard = append(keyboard, []models.InlineKeyboardButton{
		{Text: "« Back", CallbackData: CallbackBack},
	})

	return &models.InlineKeyboardMarkup{
		InlineKeyboard: keyboard,
	}
}
