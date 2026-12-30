package web

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
	"pgregory.net/rapid"
)

// makeHash builds a stored-hash string with the given parameters so verify
// tests can reach the parameter checks without hashPassword's fixed cost.
func makeHash(memory, passes uint32, threads uint8, salt, key []byte) string {
	encode := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("argon2id$%d$%d$%d$%s$%s", memory, passes, threads, encode(salt), encode(key))
}

func TestPasswordRoundTripProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		password := rapid.String().Draw(t, "password")
		hash := hashPassword(password)
		ok, err := verifyPassword(hash, password)
		if err != nil || !ok {
			t.Fatalf("verifyPassword(hashPassword(%q), same) = %v, %v; want true, nil", password, ok, err)
		}
		ok, err = verifyPassword(hash, password+"x")
		if err != nil || ok {
			t.Fatalf("verifyPassword(hash, wrong) = %v, %v; want false, nil", ok, err)
		}
	})
}

func TestVerifyPasswordRejectsOutOfEnvelopeProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Draw parameters biased out of envelope so no expensive derivation runs.
		badMemory := rapid.OneOf(
			rapid.Just[uint32](0),
			rapid.Uint32Range(maxArgonMemoryKiB+1, 1<<20),
		).Draw(t, "memory")
		badPasses := rapid.OneOf(
			rapid.Just[uint32](0),
			rapid.Uint32Range(maxArgonPasses+1, 1000),
		).Draw(t, "passes")
		badThreads := rapid.OneOf(
			rapid.Just[uint8](0),
			rapid.Uint8Range(maxArgonThreads+1, 255),
		).Draw(t, "threads")
		salt := make([]byte, 16)
		key := make([]byte, 32)
		salt[0] = 1
		key[0] = 2
		hash := makeHash(badMemory, badPasses, badThreads, salt, key)
		ok, err := verifyPassword(hash, "whatever-password")
		if ok || !errors.Is(err, errBadHash) {
			t.Fatalf("verifyPassword(out-of-envelope %d/%d/%d) = %v, %v; want false, errBadHash", badMemory, badPasses, badThreads, ok, err)
		}
	})
}

func TestVerifyPasswordRejectsMalformedHashes(t *testing.T) {
	salt16 := strings.Repeat("s", 16)
	key32 := strings.Repeat("k", 32)
	enc := base64.RawStdEncoding.EncodeToString
	validSalt := enc([]byte(salt16))
	validKey := enc([]byte(key32))

	cases := map[string]string{
		"empty key":        fmt.Sprintf("argon2id$19456$2$1$%s$", validSalt),
		"empty salt":       fmt.Sprintf("argon2id$19456$2$1$$%s", validKey),
		"short salt":       makeHash(19456, 2, 1, []byte("1234567"), []byte(key32)),
		"short key":        makeHash(19456, 2, 1, []byte(salt16), []byte(strings.Repeat("k", 15))),
		"oversized key":    makeHash(19456, 2, 1, []byte(salt16), []byte(strings.Repeat("k", 65))),
		"zero memory":      makeHash(0, 2, 1, []byte(salt16), []byte(key32)),
		"huge memory":      makeHash(4294967295, 2, 1, []byte(salt16), []byte(key32)),
		"zero passes":      makeHash(19456, 0, 1, []byte(salt16), []byte(key32)),
		"too many passes":  makeHash(19456, 11, 1, []byte(salt16), []byte(key32)),
		"zero threads":     makeHash(19456, 2, 0, []byte(salt16), []byte(key32)),
		"too many threads": makeHash(19456, 2, 9, []byte(salt16), []byte(key32)),
		"negative memory":  fmt.Sprintf("argon2id$-1$2$1$%s$%s", validSalt, validKey),
		"overflow memory":  fmt.Sprintf("argon2id$99999999999999999999$2$1$%s$%s", validSalt, validKey),
		"wrong prefix":     fmt.Sprintf("argon2i$19456$2$1$%s$%s", validSalt, validKey),
		"missing segment":  fmt.Sprintf("argon2id$19456$2$1$%s", validSalt),
		"garbage":          "not-a-hash",
		"empty":            "",
	}
	for name, hash := range cases {
		t.Run(name, func(t *testing.T) {
			ok, err := verifyPassword(hash, "some-password")
			if ok || !errors.Is(err, errBadHash) {
				t.Fatalf("verifyPassword = %v, %v; want false, errBadHash", ok, err)
			}
		})
	}
}

func TestVerifyPasswordAcceptsInEnvelopeBoundaryHashes(t *testing.T) {
	// Cheap in-envelope hashes (small memory) with boundary salt/key lengths.
	for _, keyLen := range []uint32{16, 64} {
		salt := []byte("12345678") // 8 bytes, the minimum
		key := argon2.IDKey([]byte("boundary-password"), salt, 1, 64, 1, keyLen)
		hash := makeHash(64, 1, 1, salt, key)
		ok, err := verifyPassword(hash, "boundary-password")
		if err != nil || !ok {
			t.Fatalf("keyLen=%d: verify = %v, %v; want true, nil", keyLen, ok, err)
		}
		ok, err = verifyPassword(hash, "wrong-password")
		if err != nil || ok {
			t.Fatalf("keyLen=%d wrong password: verify = %v, %v; want false, nil", keyLen, ok, err)
		}
	}
}
