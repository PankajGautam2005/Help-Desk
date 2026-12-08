package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config holds validated application configuration loaded from environment variables.
type Config struct {
	AppEnv           string
	ServerPort       string
	LogLevel         string
	DatabaseURL      string
	JWTAccessSecret  string
	JWTRefreshSecret string
	JWTAccessTTL     time.Duration
	JWTRefreshTTL    time.Duration
	OllamaBaseURL    string
	OllamaModel      string
	OllamaTimeout    time.Duration
	WorkerCount      int
	WorkerQueueSize  int

	// MigrateOnStart applies pending SQL migrations when the API starts.
	MigrateOnStart bool

	// Optional bootstrap admin. When AdminEmail is set, an admin account with these
	// credentials is created on startup if no user with that email exists yet.
	AdminName     string
	AdminEmail    string
	AdminPassword string
}

// Load reads optional .env files and validates required environment variables.
func Load() (*Config, error) {
	// Ignore missing .env so container/CI environments using real env vars work cleanly.
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("load .env file: %w", err)
	}

	accessTTL, err := getDurationEnv("JWT_ACCESS_TTL", 15*time.Minute)
	if err != nil {
		return nil, err
	}

	refreshTTL, err := getDurationEnv("JWT_REFRESH_TTL", 168*time.Hour)
	if err != nil {
		return nil, err
	}

	ollamaTimeout, err := getDurationEnv("OLLAMA_TIMEOUT", 60*time.Second)
	if err != nil {
		return nil, err
	}

	workerCount, err := getIntEnv("WORKER_COUNT", 4)
	if err != nil {
		return nil, err
	}

	workerQueueSize, err := getIntEnv("WORKER_QUEUE_SIZE", 100)
	if err != nil {
		return nil, err
	}

	migrateOnStart, err := getBoolEnv("MIGRATE_ON_START", true)
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		AppEnv:           getStringEnv("APP_ENV", "development"),
		ServerPort:       getStringEnv("SERVER_PORT", "8080"),
		LogLevel:         strings.ToLower(getStringEnv("LOG_LEVEL", "info")),
		DatabaseURL:      strings.TrimSpace(os.Getenv("DATABASE_URL")),
		JWTAccessSecret:  strings.TrimSpace(os.Getenv("JWT_ACCESS_SECRET")),
		JWTRefreshSecret: strings.TrimSpace(os.Getenv("JWT_REFRESH_SECRET")),
		JWTAccessTTL:     accessTTL,
		JWTRefreshTTL:    refreshTTL,
		OllamaBaseURL:    strings.TrimRight(getStringEnv("OLLAMA_BASE_URL", "http://localhost:11434"), "/"),
		OllamaModel:      getStringEnv("OLLAMA_MODEL", "llama3.1:8b"),
		OllamaTimeout:    ollamaTimeout,
		WorkerCount:      workerCount,
		WorkerQueueSize:  workerQueueSize,
		MigrateOnStart:   migrateOnStart,
		AdminName:        getStringEnv("ADMIN_NAME", "Administrator"),
		AdminEmail:       strings.ToLower(strings.TrimSpace(os.Getenv("ADMIN_EMAIL"))),
		AdminPassword:    os.Getenv("ADMIN_PASSWORD"),
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

// Validate ensures mandatory configuration values are present and sensible.
func (c *Config) Validate() error {
	if c.DatabaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	if _, err := strconv.Atoi(c.ServerPort); err != nil {
		return fmt.Errorf("SERVER_PORT must be numeric: %w", err)
	}
	if c.JWTAccessSecret == "" {
		return errors.New("JWT_ACCESS_SECRET is required")
	}
	if c.JWTRefreshSecret == "" {
		return errors.New("JWT_REFRESH_SECRET is required")
	}
	if c.JWTAccessTTL <= 0 {
		return errors.New("JWT_ACCESS_TTL must be positive")
	}
	if c.JWTRefreshTTL <= 0 {
		return errors.New("JWT_REFRESH_TTL must be positive")
	}
	if c.OllamaBaseURL == "" {
		return errors.New("OLLAMA_BASE_URL is required")
	}
	if c.OllamaModel == "" {
		return errors.New("OLLAMA_MODEL is required")
	}
	if c.OllamaTimeout <= 0 {
		return errors.New("OLLAMA_TIMEOUT must be positive")
	}
	if c.WorkerCount <= 0 {
		return errors.New("WORKER_COUNT must be positive")
	}
	if c.WorkerQueueSize <= 0 {
		return errors.New("WORKER_QUEUE_SIZE must be positive")
	}
	if (c.AdminEmail == "") != (c.AdminPassword == "") {
		return errors.New("ADMIN_EMAIL and ADMIN_PASSWORD must be set together")
	}
	return nil
}

func getBoolEnv(key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	val, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean: %w", key, err)
	}
	return val, nil
}

func getStringEnv(key, fallback string) string {
	if val := strings.TrimSpace(os.Getenv(key)); val != "" {
		return val
	}
	return fallback
}

func getIntEnv(key string, fallback int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	val, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid integer: %w", key, err)
	}
	return val, nil
}

func getDurationEnv(key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	val, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid duration: %w", key, err)
	}
	return val, nil
}
