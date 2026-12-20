package auth

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/auth/db"
	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/platform/jwtauth"
)

const (
	mfaTTL         = 5 * time.Minute
	maxMFAAttempts = 5
	mfaWindow      = 10 * time.Minute
	recoveryCount  = 10
)

type TotpSetup struct {
	Secret string
	URL    string
}

func mfaKey(userID uuid.UUID) string { return "mfa:attempts:" + userID.String() }

func (s *Service) TotpEnabled(ctx context.Context, userID uuid.UUID) (bool, error) {
	t, err := s.repo.GetTotp(ctx, userID)
	if errors.Is(err, ErrTotpNotSetup) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return t.ConfirmedAt != nil, nil
}

func (s *Service) confirmedTotp(ctx context.Context, userID uuid.UUID) (db.UserTotp, error) {
	t, err := s.repo.GetTotp(ctx, userID)
	if err != nil {
		return db.UserTotp{}, err
	}
	if t.ConfirmedAt == nil {
		return db.UserTotp{}, ErrTotpNotSetup
	}
	return t, nil
}

func (s *Service) checkTotp(ctx context.Context, userID uuid.UUID, t db.UserTotp, code string) (int64, error) {
	if err := s.limiter.Hit(ctx, mfaKey(userID), maxMFAAttempts, mfaWindow); err != nil {
		return 0, err
	}
	secret, err := decryptSecret(s.cfg.TOTPKey, userID[:], t.SecretEnc)
	if err != nil {
		return 0, err
	}
	step, ok := matchStep(secret, strings.TrimSpace(code), time.Now())
	if !ok {
		return 0, ErrInvalidCode
	}
	return step, nil
}

func (s *Service) TotpSetupStart(ctx context.Context, userID uuid.UUID) (*TotpSetup, error) {
	user, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	enabled, err := s.TotpEnabled(ctx, userID)
	if err != nil {
		return nil, err
	}
	if enabled {
		return nil, ErrTotpAlreadyEnabled
	}

	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      s.cfg.Issuer,
		AccountName: user.Email,
		Period:      totpPeriod,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return nil, err
	}
	enc, err := encryptSecret(s.cfg.TOTPKey, userID[:], key.Secret())
	if err != nil {
		return nil, err
	}
	if err := s.repo.SaveTotpSecret(ctx, userID, enc); err != nil {
		return nil, err
	}
	return &TotpSetup{Secret: key.Secret(), URL: key.URL()}, nil
}

func (s *Service) TotpSetupConfirm(ctx context.Context, userID uuid.UUID, code string) ([]string, error) {
	t, err := s.repo.GetTotp(ctx, userID)
	if err != nil {
		return nil, err
	}
	if t.ConfirmedAt != nil {
		return nil, ErrTotpAlreadyEnabled
	}
	step, err := s.checkTotp(ctx, userID, t, code)
	if err != nil {
		return nil, err
	}
	codes, hashes, err := newRecoveryCodes(recoveryCount)
	if err != nil {
		return nil, err
	}
	if err := s.repo.ConfirmTotp(ctx, userID, step, hashes); err != nil {
		return nil, err
	}
	return codes, nil
}

func (s *Service) VerifyTotp(ctx context.Context, mfaToken, code string) (*AuthResult, error) {
	userID, err := jwtauth.ParseMFA(s.cfg.JWTSecret, mfaToken)
	if err != nil {
		return nil, ErrInvalidCredentials
	}
	t, err := s.confirmedTotp(ctx, userID)
	if err != nil {
		return nil, err
	}
	step, err := s.checkTotp(ctx, userID, t, code)
	if err != nil {
		return nil, err
	}
	if err := s.repo.MarkTotpStepUsed(ctx, userID, step); err != nil {
		return nil, err
	}

	s.limiter.Reset(ctx, mfaKey(userID))

	user, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.issue(ctx, user)
}

func (s *Service) VerifyRecoveryCode(ctx context.Context, mfaToken, code string) (*AuthResult, int, error) {
	userID, err := jwtauth.ParseMFA(s.cfg.JWTSecret, mfaToken)
	if err != nil {
		return nil, 0, ErrInvalidCredentials
	}
	if err := s.limiter.Hit(ctx, mfaKey(userID), maxMFAAttempts, mfaWindow); err != nil {
		return nil, 0, err
	}
	if err := s.repo.UseRecoveryCode(ctx, userID, hashRecoveryCode(code)); err != nil {
		return nil, 0, err
	}
	s.limiter.Reset(ctx, mfaKey(userID))

	remaining, err := s.repo.CountUnusedRecoveryCodes(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	user, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	res, err := s.issue(ctx, user)
	return res, remaining, err
}

func (s *Service) TotpDisable(ctx context.Context, userID uuid.UUID, password, code string) error {
	user, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)) != nil {
		return ErrInvalidCredentials
	}
	t, err := s.confirmedTotp(ctx, userID)
	if err != nil {
		return err
	}
	step, err := s.checkTotp(ctx, userID, t, code)
	if err != nil {
		return err
	}
	return s.repo.DisableTotp(ctx, userID, step)
}

func (s *Service) RegenerateRecoveryCodes(ctx context.Context, userID uuid.UUID, code string) ([]string, error) {
	t, err := s.confirmedTotp(ctx, userID)
	if err != nil {
		return nil, err
	}
	step, err := s.checkTotp(ctx, userID, t, code)
	if err != nil {
		return nil, err
	}
	codes, hashes, err := newRecoveryCodes(recoveryCount)
	if err != nil {
		return nil, err
	}
	if err := s.repo.ReplaceRecoveryCodes(ctx, userID, step, hashes); err != nil {
		return nil, err
	}
	return codes, nil
}
