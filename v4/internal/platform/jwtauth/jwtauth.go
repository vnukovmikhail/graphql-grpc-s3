package jwtauth

import (
	"errors"
	"time"

	gojwt "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const (
	purposeAccess = "access"
	purposeMFA    = "mfa"
)

type claims struct {
	Purpose string `json:"purpose"`
	gojwt.RegisteredClaims
}

func sign(secret []byte, purpose string, userID uuid.UUID, ttl time.Duration) (string, time.Time, error) {
	now := time.Now()
	exp := now.Add(ttl)
	c := claims{
		Purpose: purpose,
		RegisteredClaims: gojwt.RegisteredClaims{
			Subject:   userID.String(),
			IssuedAt:  gojwt.NewNumericDate(now),
			ExpiresAt: gojwt.NewNumericDate(exp),
		},
	}
	signed, err := gojwt.NewWithClaims(gojwt.SigningMethodHS256, c).SignedString(secret)
	return signed, exp, err
}

func parse(secret []byte, purpose, token string) (uuid.UUID, error) {
	var c claims
	_, err := gojwt.ParseWithClaims(token, &c, func(*gojwt.Token) (any, error) {
		return secret, nil
	}, gojwt.WithValidMethods([]string{"HS256"}), gojwt.WithExpirationRequired())
	if err != nil {
		return uuid.Nil, err
	}
	if c.Purpose != purpose {
		return uuid.Nil, errors.New("wrong token purpose")
	}
	return uuid.Parse(c.Subject)
}

func Sign(secret []byte, userID uuid.UUID, ttl time.Duration) (string, time.Time, error) {
	return sign(secret, purposeAccess, userID, ttl)
}

func Parse(secret []byte, token string) (uuid.UUID, error) {
	return parse(secret, purposeAccess, token)
}

func SignMFA(secret []byte, userID uuid.UUID, ttl time.Duration) (string, time.Time, error) {
	return sign(secret, purposeMFA, userID, ttl)
}

func ParseMFA(secret []byte, token string) (uuid.UUID, error) {
	return parse(secret, purposeMFA, token)
}
