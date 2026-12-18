package auth

import (
	"fmt"
	"strings"
	"unicode"
)

var commonWeakPasswords = map[string]bool{
	"admin123":    true,
	"password":    true,
	"password123": true,
	"123456":      true,
	"12345678":    true,
	"qwerty123":   true,
	"changeme":    true,
}

// ValidatePasswordStrength enforces a baseline for local accounts.
func ValidatePasswordStrength(password string) error {
	if len([]rune(password)) < 8 {
		return fmt.Errorf("password must be at least 8 characters")
	}
	if commonWeakPasswords[strings.ToLower(strings.TrimSpace(password))] {
		return fmt.Errorf("password is too common")
	}
	return nil
}

// ValidateStrongAdminPassword enforces stronger complexity for release-mode bootstrap admins.
func ValidateStrongAdminPassword(password string) error {
	if err := ValidatePasswordStrength(password); err != nil {
		return err
	}
	if len([]rune(password)) < 12 {
		return fmt.Errorf("password must be at least 12 characters")
	}
	var hasLower, hasUpper, hasDigit, hasSymbol bool
	for _, r := range password {
		switch {
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsDigit(r):
			hasDigit = true
		case unicode.IsPunct(r) || unicode.IsSymbol(r):
			hasSymbol = true
		}
	}
	classes := 0
	for _, ok := range []bool{hasLower, hasUpper, hasDigit, hasSymbol} {
		if ok {
			classes++
		}
	}
	if classes < 3 {
		return fmt.Errorf("password must include at least 3 of: lowercase, uppercase, digit, symbol")
	}
	return nil
}
