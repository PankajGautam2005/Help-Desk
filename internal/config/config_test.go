package config

import (
	"testing"
	"time"
)

func TestLoadFromEnv(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/helpdesk?sslmode=disable")
	t.Setenv("JWT_ACCESS_SECRET", "access-secret")
	t.Setenv("JWT_REFRESH_SECRET", "refresh-secret")
	t.Setenv("OLLAMA_BASE_URL", "http://localhost:11434/")
	t.Setenv("OLLAMA_MODEL", "llama3.1:8b")
	t.Setenv("OLLAMA_TIMEOUT", "45s")
	t.Setenv("WORKER_COUNT", "6")
	t.Setenv("WORKER_QUEUE_SIZE", "200")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if cfg.ServerPort != "8080" {
		t.Fatalf("expected default port 8080, got %s", cfg.ServerPort)
	}
	if cfg.OllamaBaseURL != "http://localhost:11434" {
		t.Fatalf("expected trailing slash trimmed, got %s", cfg.OllamaBaseURL)
	}
	if cfg.OllamaTimeout != 45*time.Second {
		t.Fatalf("expected 45s timeout, got %s", cfg.OllamaTimeout)
	}
	if cfg.WorkerCount != 6 || cfg.WorkerQueueSize != 200 {
		t.Fatalf("unexpected worker config: count=%d queue=%d", cfg.WorkerCount, cfg.WorkerQueueSize)
	}
	if !cfg.MigrateOnStart {
		t.Fatal("expected MIGRATE_ON_START to default to true")
	}
	if cfg.AdminEmail != "" || cfg.AdminName != "Administrator" {
		t.Fatalf("unexpected admin defaults: name=%q email=%q", cfg.AdminName, cfg.AdminEmail)
	}
}

func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/helpdesk?sslmode=disable")
	t.Setenv("JWT_ACCESS_SECRET", "access-secret")
	t.Setenv("JWT_REFRESH_SECRET", "refresh-secret")
}

func TestLoadAdminBootstrapAndMigrateFlag(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("MIGRATE_ON_START", "false")
	t.Setenv("ADMIN_EMAIL", "  Admin@Example.com ")
	t.Setenv("ADMIN_PASSWORD", "supersecret")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if cfg.MigrateOnStart {
		t.Fatal("expected MIGRATE_ON_START=false to be honoured")
	}
	if cfg.AdminEmail != "admin@example.com" {
		t.Fatalf("expected normalized admin email, got %q", cfg.AdminEmail)
	}
}

func TestLoadRejectsInvalidBootstrapConfig(t *testing.T) {
	cases := map[string]map[string]string{
		"email without password": {"ADMIN_EMAIL": "admin@example.com"},
		"password without email": {"ADMIN_PASSWORD": "supersecret"},
		"non-boolean migrate":    {"MIGRATE_ON_START": "sometimes"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			setRequiredEnv(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err == nil {
				t.Fatal("expected configuration error")
			}
		})
	}
}

func TestValidateRequiresMandatoryFields(t *testing.T) {
	cfg := &Config{
		ServerPort:       "8080",
		DatabaseURL:      "",
		JWTAccessSecret:  "a",
		JWTRefreshSecret: "b",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
		OllamaBaseURL:    "http://localhost:11434",
		OllamaModel:      "llama3.1:8b",
		OllamaTimeout:    time.Second,
		WorkerCount:      1,
		WorkerQueueSize:  1,
	}

	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error when DATABASE_URL is empty")
	}
}
