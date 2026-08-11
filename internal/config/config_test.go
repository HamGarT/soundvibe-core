package config

import (
	"strings"
	"testing"
)

// setValidEnv deja el entorno en un estado que Load acepta. t.Setenv restaura
// los valores al terminar cada test.
func setValidEnv(t *testing.T) {
	t.Helper()

	t.Setenv("CORE_DB_PASSWORD", "una-password-de-base-de-datos")
	t.Setenv("JWT_ACCESS_SECRET", strings.Repeat("a", 40))
	t.Setenv("JWT_REFRESH_SECRET", strings.Repeat("r", 40))
	t.Setenv("INTERNAL_API_KEY", strings.Repeat("k", 24))
}

func TestLoadDefaults(t *testing.T) {
	setValidEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Port != "8091" {
		t.Errorf("Port = %q, se esperaba 8091", cfg.Port)
	}
	if cfg.JWT.AccessTTL.Minutes() != 15 {
		t.Errorf("AccessTTL = %v, se esperaban 15 min", cfg.JWT.AccessTTL)
	}
	if cfg.JWT.RefreshTTL.Hours() != 30*24 {
		t.Errorf("RefreshTTL = %v, se esperaban 30 dias", cfg.JWT.RefreshTTL)
	}
	if len(cfg.CORSAllowedOrigins) != 0 {
		t.Errorf("CORSAllowedOrigins = %v, se esperaba vacio por defecto", cfg.CORSAllowedOrigins)
	}
}

func TestLoadRejectsWeakSecrets(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
	}{
		{"password de BD vacia", "CORE_DB_PASSWORD", ""},
		{"access secret corto", "JWT_ACCESS_SECRET", "corto"},
		{"refresh secret corto", "JWT_REFRESH_SECRET", "corto"},
		{"api key interna corta", "INTERNAL_API_KEY", "corta"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv(tc.key, tc.value)

			_, err := Load()
			if err == nil {
				t.Fatalf("se esperaba error con %s = %q", tc.key, tc.value)
			}
			if !strings.Contains(err.Error(), strings.SplitN(tc.key, " ", 2)[0]) {
				t.Errorf("el error deberia mencionar %s, dijo: %v", tc.key, err)
			}
		})
	}
}

func TestLoadRejectsInvalidNumbers(t *testing.T) {
	for _, key := range []string{
		"JWT_ACCESS_TTL_MINUTES",
		"JWT_REFRESH_TTL_DAYS",
		"CORE_DB_MAX_CONNS",
		"AUTH_RATE_LIMIT_PER_MINUTE",
	} {
		t.Run(key, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv(key, "no-es-un-numero")
			if _, err := Load(); err == nil {
				t.Errorf("se esperaba error con %s invalido", key)
			}

			t.Setenv(key, "0")
			if _, err := Load(); err == nil {
				t.Errorf("se esperaba error con %s en cero", key)
			}
		})
	}
}

func TestLoadParsesCORSOrigins(t *testing.T) {
	setValidEnv(t)
	t.Setenv("CORS_ALLOWED_ORIGINS", " https://admin.soundvibe.app , https://otro.test ,")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	want := []string{"https://admin.soundvibe.app", "https://otro.test"}
	if len(cfg.CORSAllowedOrigins) != len(want) {
		t.Fatalf("origins = %v, se esperaba %v", cfg.CORSAllowedOrigins, want)
	}
	for i, origin := range want {
		if cfg.CORSAllowedOrigins[i] != origin {
			t.Errorf("origin[%d] = %q, se esperaba %q", i, cfg.CORSAllowedOrigins[i], origin)
		}
	}
}

func TestDSNEscapesPassword(t *testing.T) {
	db := DBConfig{
		Host: "core-db", Port: "5432", Name: "soundvibe_core",
		User: "soundvibe", Password: "p@ss/word con espacios", SSLMode: "disable",
	}

	dsn := db.DSN()
	// Sin escapar, una password con @ o / rompe el parseo del DSN.
	if strings.Contains(dsn, "p@ss/word") {
		t.Errorf("la password no quedo escapada en el DSN: %s", dsn)
	}
	if !strings.HasSuffix(dsn, "/soundvibe_core?sslmode=disable") {
		t.Errorf("DSN mal formado: %s", dsn)
	}
}
