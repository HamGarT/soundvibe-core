package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/soundvibe/core/internal/config"
)

func testJWTConfig() config.JWTConfig {
	return config.JWTConfig{
		AccessSecret:  []byte("secreto-de-access-para-tests-0123456789"),
		RefreshSecret: []byte("secreto-de-refresh-para-tests-9876543210"),
		AccessTTL:     15 * time.Minute,
		RefreshTTL:    30 * 24 * time.Hour,
	}
}

func TestAccessTokenRoundTrip(t *testing.T) {
	manager := NewTokenManager(testJWTConfig())
	userID := uuid.New()

	token, expiresAt, err := manager.NewAccessToken(userID, "ana")
	if err != nil {
		t.Fatalf("NewAccessToken: %v", err)
	}
	if !expiresAt.After(time.Now()) {
		t.Error("el token deberia expirar en el futuro")
	}

	claims, err := manager.ParseAccessToken(token)
	if err != nil {
		t.Fatalf("ParseAccessToken: %v", err)
	}
	if claims.Subject != userID.String() {
		t.Errorf("subject = %q, se esperaba %q", claims.Subject, userID)
	}
	if claims.Username != "ana" {
		t.Errorf("username = %q, se esperaba ana", claims.Username)
	}
}

func TestParseAccessTokenRejectsExpired(t *testing.T) {
	manager := NewTokenManager(testJWTConfig())

	// Se emite el token con el reloj corrido una hora al pasado, de modo que ya
	// nazca vencido para el reloj real.
	manager.now = func() time.Time { return time.Now().Add(-time.Hour) }
	token, _, err := manager.NewAccessToken(uuid.New(), "ana")
	if err != nil {
		t.Fatalf("NewAccessToken: %v", err)
	}

	manager.now = time.Now
	if _, err := manager.ParseAccessToken(token); err == nil {
		t.Error("un token vencido deberia ser rechazado")
	}
}

func TestParseAccessTokenRejectsForeignSignature(t *testing.T) {
	issuer := NewTokenManager(testJWTConfig())
	token, _, err := issuer.NewAccessToken(uuid.New(), "ana")
	if err != nil {
		t.Fatalf("NewAccessToken: %v", err)
	}

	other := testJWTConfig()
	other.AccessSecret = []byte("otro-secreto-completamente-distinto-01")
	if _, err := NewTokenManager(other).ParseAccessToken(token); err == nil {
		t.Error("un token firmado con otro secreto deberia ser rechazado")
	}
}

func TestParseAccessTokenRejectsUnsignedToken(t *testing.T) {
	manager := NewTokenManager(testJWTConfig())

	// alg=none con el payload en claro: el ataque clasico contra
	// implementaciones que no fijan los metodos de firma admitidos.
	unsigned := "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0." +
		"eyJzdWIiOiI2YmE3YjgxMC05ZGFkLTExZDEtODBiNC0wMGMwNGZkNDMwYzgiLCJ0eXAiOiJhY2Nlc3MifQ."
	if _, err := manager.ParseAccessToken(unsigned); err == nil {
		t.Error("un token con alg=none deberia ser rechazado")
	}
}

func TestRefreshTokenHashIsDeterministicAndKeyed(t *testing.T) {
	cfg := testJWTConfig()
	manager := NewTokenManager(cfg)

	plain, hash, expiresAt, err := manager.NewRefreshToken()
	if err != nil {
		t.Fatalf("NewRefreshToken: %v", err)
	}
	if plain == "" || hash == "" {
		t.Fatal("se esperaban token y hash no vacios")
	}
	if strings.Contains(hash, plain) {
		t.Error("el hash no deberia contener el token en claro")
	}
	if !expiresAt.After(time.Now().Add(29 * 24 * time.Hour)) {
		t.Errorf("expires_at = %v, se esperaban ~30 dias", expiresAt)
	}

	if manager.HashRefreshToken(plain) != hash {
		t.Error("el hash del mismo token deberia ser estable")
	}

	// Con otro secreto el mismo token da otro hash: un volcado de la tabla no
	// alcanza para reconstruir hashes validos.
	other := testJWTConfig()
	other.RefreshSecret = []byte("otro-secreto-de-refresh-0000000000000")
	if NewTokenManager(other).HashRefreshToken(plain) == hash {
		t.Error("el hash deberia depender de JWT_REFRESH_SECRET")
	}
}

func TestRefreshTokensAreUnique(t *testing.T) {
	manager := NewTokenManager(testJWTConfig())

	seen := make(map[string]struct{}, 100)
	for range 100 {
		plain, _, _, err := manager.NewRefreshToken()
		if err != nil {
			t.Fatalf("NewRefreshToken: %v", err)
		}
		if _, dup := seen[plain]; dup {
			t.Fatal("se genero un refresh token repetido")
		}
		seen[plain] = struct{}{}
	}
}

func TestHashPasswordUsesRequiredCost(t *testing.T) {
	hash, err := HashPassword("una-password-de-prueba")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}

	cost, err := bcrypt.Cost([]byte(hash))
	if err != nil {
		t.Fatalf("bcrypt.Cost: %v", err)
	}
	if cost != BcryptCost {
		t.Errorf("costo = %d, se esperaba %d", cost, BcryptCost)
	}
}

func TestCheckPassword(t *testing.T) {
	hash, err := HashPassword("la-correcta-123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}

	if !CheckPassword(hash, "la-correcta-123") {
		t.Error("la password correcta deberia validar")
	}
	if CheckPassword(hash, "la-incorrecta-123") {
		t.Error("una password incorrecta no deberia validar")
	}
	if CheckPassword("no-es-un-hash", "la-correcta-123") {
		t.Error("un hash invalido no deberia validar nada")
	}
}

func TestHashPasswordRejectsOversizedInput(t *testing.T) {
	// bcrypt trunca silenciosamente a 72 bytes; se rechaza antes para no dar
	// una falsa sensacion de seguridad con passwords largas.
	if _, err := HashPassword(strings.Repeat("x", MaxPasswordBytes+1)); err == nil {
		t.Error("se esperaba error con una password de mas de 72 bytes")
	}
}
