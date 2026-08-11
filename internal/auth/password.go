package auth

import (
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// BcryptCost es el costo minimo exigido por el plan del proyecto.
const BcryptCost = 12

// MaxPasswordBytes es el limite duro de bcrypt: ignora silenciosamente lo que
// pase de 72 bytes, asi que se rechaza antes en vez de dar una falsa sensacion
// de seguridad con passwords largas.
const MaxPasswordBytes = 72

// HashPassword deriva el hash bcrypt de una password en texto plano.
// La password nunca se registra en logs, ni siquiera truncada.
func HashPassword(plain string) (string, error) {
	if len(plain) > MaxPasswordBytes {
		return "", fmt.Errorf("la password excede %d bytes", MaxPasswordBytes)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(plain), BcryptCost)
	if err != nil {
		return "", fmt.Errorf("no se pudo hashear la password: %w", err)
	}
	return string(hash), nil
}

// CheckPassword compara una password en texto plano contra su hash.
func CheckPassword(hash, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}
