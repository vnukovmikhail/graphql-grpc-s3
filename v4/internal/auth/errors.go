package auth

import "errors"

var (
	ErrEmailTaken         = errors.New("email already registered")
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrInvalidArgument    = errors.New("invalid argument")

	ErrInvalidCode        = errors.New("invalid code")
	ErrTotpNotSetup       = errors.New("totp is not set up")
	ErrTotpAlreadyEnabled = errors.New("totp is already enabled")
	ErrTooManyAttempts    = errors.New("too many attempts, try later")
)
