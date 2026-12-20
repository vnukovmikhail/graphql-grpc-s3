package main

import (
	"fmt"
	"log"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

func GenerateTOTPSetup(issuer, accountName string) (string, string, error) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      issuer,
		AccountName: accountName,
		Period:      30,
		Digits:      6,
		SecretSize:  20,
	})
	if err != nil {
		return "", "", err
	}
	return key.URL(), key.Secret(), nil
}

func VerifyTOTPCode(code, secretBase32 string) bool {
	ok, err := totp.ValidateCustom(code, secretBase32, time.Now().UTC(), totp.ValidateOpts{
		Period:    30,
		Skew:      1,
		Digits:    6,
		Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil {
		return false
	}
	return ok
}

func main() {
	otpauthURL, secret, err := GenerateTOTPSetup("RustFS Drive", "ivan@example.com")
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("otpauth URL:", otpauthURL)
	fmt.Println("Secret (Base32):", secret)

	var input string
	fmt.Print("Enter the 6-digit code from the app:")
	fmt.Scanln(&input)

	if input == "" {
		input, _ = totp.GenerateCode(secret, time.Now().UTC())
		fmt.Println("Test code has been generated:", input)
	}

	fmt.Println("Check result:", VerifyTOTPCode(input, secret))
}
