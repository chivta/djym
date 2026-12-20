package config

import (
	"fmt"

	"github.com/caarlos0/env/v11"
	"github.com/go-playground/validator/v10"
	"github.com/joho/godotenv"
)

type Config struct {
	Port        string `env:"PORT"         validate:"required,numeric"`
	DatabaseURL string `env:"DATABASE_URL" validate:"required,url"`
	// APISecret is the static bearer token the bot presents on /v1.
	APISecret string `env:"API_SECRET" validate:"required"`
	// BotUsername is the Telegram bot's username without @, for sign-in deep links.
	BotUsername string `env:"BOT_USERNAME" validate:"required,excludes=@"`
	// CookieSecure sets Secure on auth cookies. Disable only for local HTTP.
	CookieSecure bool `env:"COOKIE_SECURE" envDefault:"true"`
	// MCPPassword is the single password that authorizes MCP clients (OAuth sign-in form).
	MCPPassword string `env:"MCP_PASSWORD" validate:"required,min=32"`
	// AllowedTelegramUserID is the Telegram user whose djym account MCP clients act as.
	AllowedTelegramUserID int64 `env:"ALLOWED_TELEGRAM_USER_ID" validate:"required,gt=0"`
	// WebhookWorkoutCreatedURL receives a signed POST for every created workout. Empty disables webhooks.
	WebhookWorkoutCreatedURL string `env:"WEBHOOK_WORKOUT_CREATED_URL" validate:"omitempty,url"`
	// WebhookSecret is the HMAC key that signs webhook requests.
	WebhookSecret string `env:"WEBHOOK_SECRET" validate:"required_with=WebhookWorkoutCreatedURL"`
}

// Load reads .env if present, falls back to OS env, and validates the result.
// Callers exit on error: the process must not start with a bad config.
func Load() (Config, error) {
	// A missing .env is fine, the variables then come from the OS environment.
	_ = godotenv.Load()

	var cfg Config
	err := env.Parse(&cfg)
	if err != nil {
		return Config{}, fmt.Errorf("parse env: %w", err)
	}

	err = validator.New().Struct(cfg)
	if err != nil {
		return Config{}, fmt.Errorf("validate config: %w", err)
	}

	return cfg, nil
}
