package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2id settings recommended by OWASP. Each hash uses 19 MiB for a moment,
// so hashSlots limits how many run at once.
const (
	argonMemory = 19 * 1024
	argonTime   = 2
	argonLanes  = 1
	keyLength   = 32
)

var hashSlots = make(chan struct{}, 2)

func argon(password string, salt []byte, memory, time uint32, lanes uint8) []byte {
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()
	return argon2.IDKey([]byte(password), salt, time, memory, lanes, keyLength)
}

func hashPassword(password string) string {
	salt := make([]byte, 16)
	rand.Read(salt) // never fails in current Go versions
	key := argon(password, salt, argonMemory, argonTime, argonLanes)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonLanes,
		enc.EncodeToString(salt), enc.EncodeToString(key))
}

func checkPassword(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var memory, time uint32
	var lanes uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &time, &lanes); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	key, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	return subtle.ConstantTimeCompare(key, argon(password, salt, memory, time, lanes)) == 1
}
