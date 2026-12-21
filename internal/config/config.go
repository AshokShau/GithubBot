package config

import (
	"os"
	"strconv"
	"strings"

	"github.com/AshokShau/gotdbot/logger"
	"github.com/joho/godotenv"
)

type Config struct {
	TelegramToken       string
	TelegramWebhookURL  string
	MongoDBURI          string
	DatabaseName        string
	GitHubWebhookSecret string
	GitHubClientID      string
	GitHubClientSecret  string
	Port                string
	EncryptionKey       string
	OwnerID             int64
}

func Load(botLogger *logger.Logger) *Config {
	_ = godotenv.Load()

	required := []string{
		"TELEGRAM_TOKEN",
		"TELEGRAM_WEBHOOK_URL",
		"MONGODB_URI",
		"GITHUB_CLIENT_ID",
		"GITHUB_CLIENT_SECRET",
		"GITHUB_WEBHOOK_SECRET",
		"ENCRYPTION_KEY",
	}

	var missing []string
	for _, key := range required {
		if os.Getenv(key) == "" {
			missing = append(missing, key)
		}
	}

	if len(missing) > 0 {
		botLogger.Errorf("Missing required environment variables: %s", strings.Join(missing, ", "))
		os.Exit(1)
	}

	var ownerID int64
	if rawOwnerID := strings.TrimSpace(os.Getenv("OWNER_ID")); rawOwnerID != "" {
		parsed, err := strconv.ParseInt(rawOwnerID, 10, 64)
		if err != nil {
			botLogger.Warnf("Invalid OWNER_ID %q, owner-only commands disabled", rawOwnerID)
		} else {
			ownerID = parsed
		}
	}

	return &Config{
		TelegramToken:       os.Getenv("TELEGRAM_TOKEN"),
		TelegramWebhookURL:  strings.TrimRight(os.Getenv("TELEGRAM_WEBHOOK_URL"), "/"),
		MongoDBURI:          os.Getenv("MONGODB_URI"),
		DatabaseName:        getEnv("DATABASE_NAME", "github_bot"),
		GitHubWebhookSecret: os.Getenv("GITHUB_WEBHOOK_SECRET"),
		GitHubClientID:      os.Getenv("GITHUB_CLIENT_ID"),
		GitHubClientSecret:  os.Getenv("GITHUB_CLIENT_SECRET"),
		Port:                getEnv("PORT", "8080"),
		EncryptionKey:       os.Getenv("ENCRYPTION_KEY"),
		OwnerID:             ownerID,
	}
}

func getEnv(key, fallback string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return fallback
}
