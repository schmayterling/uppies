package web

import (
	"encoding/base64"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestHOTPAndTOTPStandardVectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	// RFC 4226 Appendix D.
	want4226 := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
	for counter, want := range want4226 {
		if got := hotpCode(secret, uint64(counter), 6); got != want {
			t.Errorf("HOTP counter %d = %q, want %q", counter, got, want)
		}
	}
	// RFC 6238 Appendix B (SHA-1 column, 8 digits).
	vectors := []struct {
		unixSec int64
		want    string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	}
	for _, v := range vectors {
		if got := hotpCode(secret, uint64(v.unixSec/30), 8); got != v.want {
			t.Errorf("TOTP at %d = %q, want %q", v.unixSec, got, v.want)
		}
		// 6-digit production form is the last six digits, zero-padded.
		if got, want := hotpCode(secret, uint64(v.unixSec/30), 6), v.want[len(v.want)-6:]; got != want {
			t.Errorf("TOTP6 at %d = %q, want %q", v.unixSec, got, want)
		}
	}
}

func TestMatchTOTPStepWindowProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		secret := make([]byte, 20)
		for i := range secret {
			secret[i] = byte(rapid.IntRange(0, 255).Draw(t, "secret_byte"))
		}
		counter := rapid.Uint64Range(1, 1<<55).Draw(t, "counter")
		code := hotpCode(secret, counter, 6)
		// Anywhere inside the counter's own period (and the neighbouring
		// periods) the step must be found; two periods away it must not.
		for _, offset := range []int64{-30, 0, 29} {
			at := int64(counter)*30 + offset
			step, ok := matchTOTPStep(secret, at, code)
			if !ok {
				t.Fatalf("code for step %d not matched at t=%d (offset %d)", counter, at, offset)
			}
			if step < int64(counter)-1 || step > int64(counter)+1 {
				t.Fatalf("matched step %d outside window for counter %d", step, counter)
			}
		}
		if _, ok := matchTOTPStep(secret, int64(counter+2)*30, code); ok {
			t.Fatalf("code for step %d accepted two periods later", counter)
		}
		if _, ok := matchTOTPStep(secret, int64(counter-1)*30, code); ok {
			// counter-1 read as `now` means the code's step is now+1, still in window;
			// counter-3 must reject.
			if _, ok2 := matchTOTPStep(secret, int64(counter-2)*30, code); ok2 {
				t.Fatalf("code for step %d accepted three periods early", counter)
			}
		}
	})
}

func TestMFASecretEncryptionRoundTripAndTamper(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	secret := []byte("12345678901234567890")
	enc, err := encryptTOTPSecret(key, 7, secret)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(enc, "1234567890") {
		t.Fatal("ciphertext leaks the plaintext secret")
	}
	got, err := decryptTOTPSecret(key, 7, enc)
	if err != nil || string(got) != string(secret) {
		t.Fatalf("round trip: %q err=%v", got, err)
	}
	if _, err := decryptTOTPSecret(key, 8, enc); err == nil {
		t.Fatal("wrong user AAD accepted")
	}
	otherKey := make([]byte, 32)
	if _, err := decryptTOTPSecret(otherKey, 7, enc); err == nil {
		t.Fatal("wrong key accepted")
	}
	// Tampered ciphertext (flip a middle character) must fail GCM auth.
	raw, _ := base64.RawStdEncoding.DecodeString(enc)
	raw[len(raw)/2] ^= 0xff
	tampered := base64.RawStdEncoding.EncodeToString(raw)
	if _, err := decryptTOTPSecret(key, 7, tampered); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
	if _, err := decryptTOTPSecret(key, 7, "not-base64!!"); err == nil {
		t.Fatal("garbage ciphertext accepted")
	}
	enc2, _ := encryptTOTPSecret(key, 7, secret)
	if enc == enc2 {
		t.Fatal("encryption is deterministic; nonce must be random")
	}
}

func TestParseMFAKey(t *testing.T) {
	key, err := parseMFAKey("")
	if err != nil || key != nil {
		t.Fatalf("empty key: %v %v, want nil,nil (unset)", key, err)
	}
	raw := make([]byte, 32)
	encoded := base64.StdEncoding.EncodeToString(raw)
	got, err := parseMFAKey(encoded)
	if err != nil || len(got) != 32 {
		t.Fatalf("valid key: len=%d err=%v", len(got), err)
	}
	if _, err := parseMFAKey(base64.StdEncoding.EncodeToString(make([]byte, 16))); err == nil {
		t.Fatal("16-byte key accepted, want 32-byte requirement")
	}
	if _, err := parseMFAKey("!!!not-base64!!!"); err == nil {
		t.Fatal("garbage key accepted")
	}
	// Raw (unpadded) standard encoding also accepted for operator convenience.
	if _, err := parseMFAKey(strings.TrimRight(encoded, "=")); err != nil {
		t.Fatalf("raw-encoded key rejected: %v", err)
	}
}
