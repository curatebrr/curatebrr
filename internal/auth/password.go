// Copyright (c) 2025-2026, s0up and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

// Initialize at service construction so no request pays for generating the dummy
// hash. Using the real hasher keeps its argon2id parameters in sync.
var dummyPasswordHash = sync.OnceValue(func() string {
	return hashPassword(rand.Text())
})

// DummyPasswordHash returns the sign-in dummy hash for equivalent verification
// work when credentials do not exist. Initialize it before serving requests and
// always discard a dummy verification's result.
func DummyPasswordHash() string { return dummyPasswordHash() }

// HashPassword uses the same password storage for local sign-in and arr webhook
// credentials. Callers must keep the resulting hash out of public responses.
func HashPassword(password string) string { return hashPassword(password) }

// VerifyPassword compares a supplied password against its stored Argon2id hash.
func VerifyPassword(password, encoded string) bool { return verifyPassword(password, encoded) }

// These parameters match qui. The PHC string records them with the salt and
// derived key so verification does not depend on the current hashing defaults.
func hashPassword(password string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // crypto/rand.Read cannot fail on supported Go versions.
	key := argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
	return fmt.Sprintf("$argon2id$v=%d$m=65536,t=3,p=2$%s$%s", argon2.Version,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

func verifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	var memory, iterations uint32
	var parallelism uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &parallelism); err != nil {
		return false
	}
	// Reject corrupt stored parameters before passing them to argon2. The upper
	// bounds prevent a damaged hash from exhausting memory or CPU during sign-in.
	if parallelism == 0 || memory < 8*uint32(parallelism) || memory > 1024*1024 || iterations == 0 || iterations > 10 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) != 16 {
		return false
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) != 32 {
		return false
	}
	actual := argon2.IDKey([]byte(password), salt, iterations, memory, parallelism, uint32(len(key)))
	return subtle.ConstantTimeCompare(key, actual) == 1
}
