package services

import (
	"context"
	"errors"
	"math/big"
	"strings"

	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"

	"go.uber.org/zap"
)

var (
	ErrAlreadyReferred  = errors.New("user has already been referred")
	ErrReferrerNotFound = errors.New("referrer not found")
	ErrCannotSelfRefer  = errors.New("cannot refer yourself")
)

// ReferralService records referral links. The reward is not paid at signup:
// it vests when the referee makes their first real deposit, so creating throwaway
// accounts cannot mint balance.
type ReferralService struct {
	referralRepo *repositories.ReferralRepository
	userRepo     *repositories.UserRepository
	cfg          *config.Config
	logger       *zap.Logger
}

func NewReferralService(referralRepo *repositories.ReferralRepository, userRepo *repositories.UserRepository, cfg *config.Config, logger *zap.Logger) *ReferralService {
	return &ReferralService{referralRepo: referralRepo, userRepo: userRepo, cfg: cfg, logger: logger}
}

// ProcessReferral links a new user to a referrer inside a unique-constrained row.
// It never moves money; vesting happens in the settlement transaction.
func (s *ReferralService) ProcessReferral(ctx context.Context, newUserTelegramID int64, referralCode string) (bool, error) {
	referralCode = strings.ToUpper(strings.TrimSpace(referralCode))
	if referralCode == "" {
		return false, nil
	}
	already, err := s.referralRepo.ExistsByRefereeTelegramID(ctx, newUserTelegramID)
	if err != nil {
		return false, err
	}
	if already {
		return false, ErrAlreadyReferred
	}

	referrer, err := s.userRepo.GetByReferralCode(ctx, referralCode)
	if err != nil {
		return false, err
	}
	if referrer == nil {
		return false, ErrReferrerNotFound
	}
	if referrer.TelegramID == newUserTelegramID {
		return false, ErrCannotSelfRefer
	}

	referral := models.NewReferral(referrer.TelegramID, newUserTelegramID, s.cfg.Referral.RewardWei)
	if err := s.referralRepo.Create(ctx, referral); err != nil {
		return false, err
	}
	if err := s.userRepo.SetReferredBy(ctx, newUserTelegramID, referrer.TelegramID); err != nil {
		s.logger.Warn("Set referred_by failed", zap.Int64("user", newUserTelegramID), zap.Error(err))
	}
	s.logger.Info("Referral recorded (vesting pending first deposit)",
		zap.Int64("referrer", referrer.TelegramID),
		zap.Int64("referee", newUserTelegramID),
		zap.String("reward", money.FormatFull(s.cfg.Referral.RewardWei)))
	return true, nil
}

// GetReferralStats returns invite count and vested earnings.
func (s *ReferralService) GetReferralStats(ctx context.Context, telegramID int64) (int64, *big.Int, error) {
	totalInvited, err := s.referralRepo.CountByReferrer(ctx, telegramID)
	if err != nil {
		return 0, nil, err
	}
	earnings, err := s.referralRepo.SumPaidRewardsWei(ctx, telegramID)
	if err != nil {
		return 0, nil, err
	}
	return totalInvited, earnings, nil
}

// GetReferralsByReferrer returns a page of referrals for display.
func (s *ReferralService) GetReferralsByReferrer(ctx context.Context, telegramID, page, pageSize int64) ([]*models.Referral, error) {
	return s.referralRepo.GetByReferrerTelegramID(ctx, telegramID, (page-1)*pageSize, pageSize)
}
