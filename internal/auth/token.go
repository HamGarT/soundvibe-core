package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/soundvibe/core/internal/config"
)

const (
	issuer          = "soundvibe-core"
	accessTokenType = "access"
)

// Claims son los claims del access token. El refresh token NO es un JWT:
// es un valor opaco aleatorio guardado hasheado en la tabla refresh_tokens,
// para poder revocarlo del lado del servidor.
type Claims struct {
	jwt.RegisteredClaims
	TokenType string `json:"typ"`
	Username  string `json:"username"`
}

// TokenManager emite y verifica tokens.
type TokenManager struct {
	cfg config.JWTConfig
	now func() time.Time
}

func NewTokenManager(cfg config.JWTConfig) *TokenManager {
	return &TokenManager{cfg: cfg, now: time.Now}
}

// AccessTTL expone la vida del access token para poder devolverla al cliente.
func (t *TokenManager) AccessTTL() time.Duration { return t.cfg.AccessTTL }

// RefreshTTL expone la vida del refresh token.
func (t *TokenManager) RefreshTTL() time.Duration { return t.cfg.RefreshTTL }

// NewAccessToken firma un JWT de vida corta para el usuario dado.
func (t *TokenManager) NewAccessToken(userID uuid.UUID, username string) (string, time.Time, error) {
	now := t.now().UTC()
	expiresAt := now.Add(t.cfg.AccessTTL)

	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.String(),
			Issuer:    issuer,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			ID:        uuid.NewString(),
		},
		TokenType: accessTokenType,
		Username:  username,
	}

	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(t.cfg.AccessSecret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("no se pudo firmar el access token: %w", err)
	}
	return signed, expiresAt, nil
}

// ParseAccessToken verifica firma, vigencia, issuer y tipo de token.
func (t *TokenManager) ParseAccessToken(raw string) (*Claims, error) {
	claims := &Claims{}
	_, err := jwt.ParseWithClaims(raw, claims,
		func(token *jwt.Token) (any, error) { return t.cfg.AccessSecret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(issuer),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(t.now),
	)
	if err != nil {
		return nil, fmt.Errorf("access token invalido: %w", err)
	}
	if claims.TokenType != accessTokenType {
		return nil, errors.New("access token invalido: tipo de token inesperado")
	}
	if _, err := uuid.Parse(claims.Subject); err != nil {
		return nil, fmt.Errorf("access token invalido: subject no es un UUID: %w", err)
	}
	return claims, nil
}

// NewRefreshToken genera un refresh token opaco y su hash para guardar en BD.
// Se devuelven ambos: el valor plano va al cliente una sola vez, el hash es lo
// unico que persiste.
func (t *TokenManager) NewRefreshToken() (plain, hash string, expiresAt time.Time, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", time.Time{}, fmt.Errorf("no se pudo generar el refresh token: %w", err)
	}
	plain = base64.RawURLEncoding.EncodeToString(raw)
	return plain, t.HashRefreshToken(plain), t.now().UTC().Add(t.cfg.RefreshTTL), nil
}

// HashRefreshToken deriva el hash almacenable de un refresh token.
//
// Es un HMAC-SHA256 con JWT_REFRESH_SECRET como clave, no un SHA256 pelado:
// asi un volcado de la tabla refresh_tokens no alcanza para reconstruir tokens
// validos sin conocer tambien el secreto de la aplicacion. El token ya es
// aleatorio de 256 bits, por lo que no hace falta un KDF lento como bcrypt.
func (t *TokenManager) HashRefreshToken(plain string) string {
	mac := hmac.New(sha256.New, t.cfg.RefreshSecret)
	mac.Write([]byte(plain))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
