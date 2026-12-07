package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	// Argon2id default parameters per OWASP & Design Doc Section 12.2:
	// 64 MiB memory, 3 iterations, 2 threads, 16-byte salt, 32-byte key.
	DefaultArgon2Memory      uint32 = 64 * 1024
	DefaultArgon2Iterations  uint32 = 3
	DefaultArgon2Parallelism uint8  = 2
	DefaultArgon2SaltLength  uint32 = 16
	DefaultArgon2KeyLength   uint32 = 32

	MinPasswordLength = 8
	MaxPasswordLength = 1024
	MinPINLength      = 4
	MaxPINLength      = 6

	// HouseholdPasswordHashSettingKey is the SQLite settings table key storing
	// an optional Argon2id PHC override for the household password.
	HouseholdPasswordHashSettingKey = "household_password_hash"
)

// ValidatePassword checks that password meets the household password length bounds.
func ValidatePassword(password string) error {
	if len(password) < MinPasswordLength {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLength)
	}
	if len(password) > MaxPasswordLength {
		return fmt.Errorf("password must be at most %d bytes", MaxPasswordLength)
	}
	return nil
}

// Argon2Params configures Argon2id key derivation parameters.
type Argon2Params struct {
	Memory      uint32
	Iterations  uint32
	Parallelism uint8
	SaltLength  uint32
	KeyLength   uint32
}

// DefaultArgon2Params returns strong production Argon2id parameters.
func DefaultArgon2Params() Argon2Params {
	return Argon2Params{
		Memory:      DefaultArgon2Memory,
		Iterations:  DefaultArgon2Iterations,
		Parallelism: DefaultArgon2Parallelism,
		SaltLength:  DefaultArgon2SaltLength,
		KeyLength:   DefaultArgon2KeyLength,
	}
}

// HashPassword hashes password with Argon2id using DefaultArgon2Params and
// returns a PHC-formatted string: $argon2id$v=19$m=...,t=...,p=...$<salt>$<hash>.
func HashPassword(password string) (string, error) {
	return HashPasswordWithParams(password, DefaultArgon2Params())
}

// HashPasswordWithParams hashes secret with Argon2id using explicit parameters.
func HashPasswordWithParams(secret string, p Argon2Params) (string, error) {
	if secret == "" {
		return "", errors.New("secret must not be empty")
	}
	if p.Memory == 0 || p.Iterations == 0 || p.Parallelism == 0 || p.SaltLength < 8 || p.KeyLength < 16 {
		return "", errors.New("invalid argon2id parameters")
	}

	salt := make([]byte, p.SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}

	hash := argon2.IDKey([]byte(secret), salt, p.Iterations, p.Memory, p.Parallelism, p.KeyLength)
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)

	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		p.Memory,
		p.Iterations,
		p.Parallelism,
		b64Salt,
		b64Hash,
	), nil
}

type parsedPHC struct {
	params Argon2Params
	salt   []byte
	hash   []byte
}

func parsePHC(encoded string) (parsedPHC, error) {
	encoded = strings.TrimSpace(encoded)
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" {
		return parsedPHC{}, errors.New("invalid argon2id PHC format")
	}
	if parts[1] != "argon2id" {
		return parsedPHC{}, fmt.Errorf("unsupported hash algorithm %q (expected argon2id)", parts[1])
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return parsedPHC{}, fmt.Errorf("unsupported argon2id version %q", parts[2])
	}

	var memory, iterations uint32
	var parallelism uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &parallelism); err != nil {
		return parsedPHC{}, fmt.Errorf("invalid argon2id parameters %q", parts[3])
	}
	if memory == 0 || iterations == 0 || parallelism == 0 {
		return parsedPHC{}, errors.New("argon2id parameters must be positive")
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return parsedPHC{}, errors.New("invalid argon2id base64 salt (must decode to at least 8 bytes)")
	}
	hash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(hash) < 16 {
		return parsedPHC{}, errors.New("invalid argon2id base64 hash (must decode to at least 16 bytes)")
	}

	return parsedPHC{
		params: Argon2Params{
			Memory:      memory,
			Iterations:  iterations,
			Parallelism: parallelism,
			SaltLength:  uint32(len(salt)),
			KeyLength:   uint32(len(hash)),
		},
		salt: salt,
		hash: hash,
	}, nil
}

// ValidatePHCHash validates that encoded is a well-formed Argon2id PHC string.
func ValidatePHCHash(encoded string) error {
	_, err := parsePHC(encoded)
	return err
}

// VerifyPassword compares password against an Argon2id PHC hash in constant time.
func VerifyPassword(password, encodedHash string) (bool, error) {
	parsed, err := parsePHC(encodedHash)
	if err != nil {
		return false, err
	}

	computed := argon2.IDKey(
		[]byte(password),
		parsed.salt,
		parsed.params.Iterations,
		parsed.params.Memory,
		parsed.params.Parallelism,
		parsed.params.KeyLength,
	)

	match := subtle.ConstantTimeCompare(computed, parsed.hash) == 1
	return match, nil
}

// ValidatePIN validates that pin consists of 4 to 6 ASCII digits.
func ValidatePIN(pin string) error {
	if len(pin) < MinPINLength || len(pin) > MaxPINLength {
		return fmt.Errorf("profile PIN must be %d to %d digits", MinPINLength, MaxPINLength)
	}
	for i := 0; i < len(pin); i++ {
		if pin[i] < '0' || pin[i] > '9' {
			return errors.New("profile PIN must contain only digits 0-9")
		}
	}
	return nil
}

// HashPIN validates and hashes a 4-6 digit profile PIN using Argon2id.
func HashPIN(pin string) (string, error) {
	return HashPINWithParams(pin, DefaultArgon2Params())
}

// HashPINWithParams validates and hashes a 4-6 digit profile PIN with custom Argon2id params.
func HashPINWithParams(pin string, params Argon2Params) (string, error) {
	if err := ValidatePIN(pin); err != nil {
		return "", err
	}
	return HashPasswordWithParams(pin, params)
}

// VerifyPIN verifies a profile PIN against an Argon2id PHC hash in constant time.
func VerifyPIN(pin, encodedHash string) (bool, error) {
	if err := ValidatePIN(pin); err != nil {
		return false, nil
	}
	return VerifyPassword(pin, encodedHash)
}

// PINFingerprint returns a non-secret SHA-256 hex fingerprint of a profile's
// Argon2id pin_hash, used to version session unlock grants so PIN changes
// immediately invalidate earlier unlocks in all sessions.
func PINFingerprint(pinHash string) string {
	pinHash = strings.TrimSpace(pinHash)
	if pinHash == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(pinHash))
	return hex.EncodeToString(sum[:])
}
