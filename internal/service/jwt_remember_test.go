package service

import (
	"github.com/SchemaBio/Octopus/internal/config"
	"github.com/SchemaBio/Octopus/internal/model"
	"testing"
	"time"
)

func TestRememberPreferenceSurvivesTokenRotation(t *testing.T) {
	svc := NewJWTService(&config.Config{JWT: config.JWTConfig{Secret: "fixture-session-key", ExpireDuration: time.Minute, RefreshDuration: time.Hour}})
	for _, remember := range []bool{false, true} {
		_, token, _, err := svc.GenerateSessionTokens(&model.User{ID: 1}, remember)
		if err != nil {
			t.Fatal(err)
		}
		access, refresh, _, err := svc.RefreshToken(token)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{access, refresh} {
			claims, err := svc.ValidateToken(value)
			if err != nil || claims.Remember != remember {
				t.Fatalf("remember=%t not preserved", remember)
			}
		}
	}
}
