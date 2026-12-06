package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"

	"go.uber.org/zap"
)

var (
	ErrUserAlreadyExists = errors.New("user already exists")
	ErrUserNotFound      = errors.New("user not found")
	ErrInvalidReferral   = errors.New("invalid referral code")
	ErrSelfReferral      = errors.New("cannot use own referral code")
)

type UserService struct {
	userRepo   *repositories.UserRepository
	systemRepo *repositories.SystemRepository
	logger     *zap.Logger
}

func NewUserService(userRepo *repositories.UserRepository, systemRepo *repositories.SystemRepository, logger *zap.Logger) *UserService {
	return &UserService{userRepo: userRepo, systemRepo: systemRepo, logger: logger}
}

// Register creates or returns a user. Wallet creation is the caller's job and
// must be idempotent, because a failure there is not a reason to deny the user.
func (s *UserService) Register(ctx context.Context, telegramID int64, username, firstName, lastName string) (*models.User, bool, error) {
	existing, err := s.userRepo.GetByTelegramID(ctx, telegramID)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		_ = s.userRepo.UpdateLastActive(ctx, telegramID)
		return existing, false, nil
	}

	referralCode, err := s.generateReferralCode(ctx)
	if err != nil {
		return nil, false, err
	}
	walletIndex, err := s.systemRepo.GetNextWalletIndex(ctx)
	if err != nil {
		return nil, false, err
	}

	user := models.NewUser(telegramID, username, firstName, lastName, referralCode, walletIndex)
	if err := s.userRepo.Create(ctx, user); err != nil {
		return nil, false, err
	}
	s.logger.Info("New user registered",
		zap.Int64("telegram_id", telegramID),
		zap.String("referral_code", referralCode),
		zap.Uint32("wallet_index", walletIndex))
	return user, true, nil
}

func (s *UserService) GetByTelegramID(ctx context.Context, telegramID int64) (*models.User, error) {
	user, err := s.userRepo.GetByTelegramID(ctx, telegramID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrUserNotFound
	}
	return user, nil
}

func (s *UserService) GetByReferralCode(ctx context.Context, code string) (*models.User, error) {
	return s.userRepo.GetByReferralCode(ctx, strings.ToUpper(strings.TrimSpace(code)))
}

func (s *UserService) ExistsByTelegramID(ctx context.Context, telegramID int64) (bool, error) {
	return s.userRepo.ExistsByTelegramID(ctx, telegramID)
}

func (s *UserService) SetReferredBy(ctx context.Context, telegramID, referrerID int64) error {
	return s.userRepo.SetReferredBy(ctx, telegramID, referrerID)
}

func (s *UserService) CountAll(ctx context.Context) (int64, error) {
	return s.userRepo.CountAll(ctx)
}

func (s *UserService) CountReferrals(ctx context.Context, referrerTelegramID int64) (int64, error) {
	return s.userRepo.CountByReferrer(ctx, referrerTelegramID)
}

func (s *UserService) GetAllPaginated(ctx context.Context, page, pageSize int64) ([]*models.User, error) {
	return s.userRepo.GetAll(ctx, (page-1)*pageSize, pageSize)
}

func (s *UserService) GetAllTelegramIDs(ctx context.Context) ([]int64, error) {
	return s.userRepo.GetAllTelegramIDs(ctx)
}

func (s *UserService) generateReferralCode(ctx context.Context) (string, error) {
	const maxAttempts = 10
	for range maxAttempts {
		code := generateRandomCode(8)
		existing, err := s.userRepo.GetByReferralCode(ctx, code)
		if err != nil {
			return "", err
		}
		if existing == nil {
			return code, nil
		}
	}
	return "", errors.New("failed to generate unique referral code")
}

func generateRandomCode(length int) string {
	const charset = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	buf := make([]byte, length)
	if _, err := rand.Read(buf); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	out := make([]byte, length)
	for i := range buf {
		out[i] = charset[int(buf[i])%len(charset)]
	}
	return string(out)
}

// newSecret returns a hex-encoded 32-byte random string, used for API keys and
// webhook signing secrets.
func newSecret(bytesLen int) (string, error) {
	buf := make([]byte, bytesLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
