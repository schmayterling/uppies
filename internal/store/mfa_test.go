package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func mfaTestUser(t *testing.T, s *Store) int64 {
	t.Helper()
	if err := s.CreateUser(context.Background(), "mfa-user", "hash", 1); err != nil {
		t.Fatal(err)
	}
	id, _, err := s.UserPasswordHash(context.Background(), "mfa-user")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMFAEnrollmentLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	userID := mfaTestUser(t, s)

	state, err := s.MFAState(ctx, userID)
	if err != nil || state.Enrolled() {
		t.Fatalf("fresh state: %+v err=%v, want unenrolled", state, err)
	}
	if err := s.SetMFAPending(ctx, userID, "enc-pending", 5000); err != nil {
		t.Fatal(err)
	}
	// Confirming after expiry must fail.
	if err := s.ConfirmMFA(ctx, userID, 42, 6000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("confirm expired pending: err=%v, want ErrNotFound", err)
	}
	if err := s.SetMFAPending(ctx, userID+9999, "enc", 999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pending for missing user: err=%v, want ErrNotFound", err)
	}
	if err := s.ConfirmMFA(ctx, userID, 42, 4000); err != nil {
		t.Fatal(err)
	}
	state, err = s.MFAState(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Enrolled() || state.SecretEnc != "enc-pending" || state.PendingSecretEnc != "" || state.LastUsedStep != 42 {
		t.Fatalf("confirmed state: %+v", state)
	}
	// Step replay guard: same/lower steps are rejected, higher accepted once.
	if ok, err := s.ConsumeMFAStep(ctx, userID, 42); err != nil || ok {
		t.Fatalf("replay step 42: ok=%v err=%v, want false,nil", ok, err)
	}
	if ok, err := s.ConsumeMFAStep(ctx, userID, 43); err != nil || !ok {
		t.Fatalf("step 43: ok=%v err=%v, want true,nil", ok, err)
	}
	if ok, err := s.ConsumeMFAStep(ctx, userID, 43); err != nil || ok {
		t.Fatalf("replay step 43: ok=%v err=%v, want false,nil", ok, err)
	}
	// Disable clears everything enrollment-related.
	if err := s.DisableMFA(ctx, userID); err != nil {
		t.Fatal(err)
	}
	state, err = s.MFAState(ctx, userID)
	if err != nil || state.Enrolled() || state.LastUsedStep != 0 {
		t.Fatalf("disabled state: %+v err=%v, want unenrolled zeroed", state, err)
	}
}

func TestMFAChallengeLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	userID := mfaTestUser(t, s)
	hash := strings.Repeat("d", 64)
	if err := s.CreateMFAChallenge(ctx, userID, hash, 5000, 1000); err != nil {
		t.Fatal(err)
	}
	c, err := s.MFAChallengeByHash(ctx, hash, 2000)
	if err != nil || c.UserID != userID || c.Attempts != 0 {
		t.Fatalf("challenge: %+v err=%v", c, err)
	}
	if _, err := s.MFAChallengeByHash(ctx, hash, 5000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired challenge: err=%v, want ErrNotFound", err)
	}
	for i := 0; i < 4; i++ {
		if err := s.RecordMFAChallengeFailure(ctx, hash, 5); err != nil {
			t.Fatal(err)
		}
	}
	c, err = s.MFAChallengeByHash(ctx, hash, 2000)
	if err != nil || c.Attempts != 4 {
		t.Fatalf("attempts after 4 failures: %+v err=%v, want 4", c, err)
	}
	if err := s.RecordMFAChallengeFailure(ctx, hash, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MFAChallengeByHash(ctx, hash, 2000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("challenge after max attempts: err=%v, want deleted", err)
	}
	if err := s.RecordMFAChallengeFailure(ctx, hash, 5); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failure on deleted challenge: err=%v, want ErrNotFound", err)
	}
	// Delete is idempotent.
	if err := s.DeleteMFAChallenge(ctx, hash); err != nil {
		t.Fatal(err)
	}
}

func TestMFARecoveryCodesSingleUseAndReplace(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	userID := mfaTestUser(t, s)
	h1 := strings.Repeat("e", 64)
	h2 := strings.Repeat("f", 64)
	if err := s.ReplaceRecoveryCodes(ctx, userID, []string{h1, h2}, 1000); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ConsumeRecoveryCode(ctx, userID, h1, 2000); err != nil || !ok {
		t.Fatalf("consume h1: ok=%v err=%v, want true", ok, err)
	}
	if ok, err := s.ConsumeRecoveryCode(ctx, userID, h1, 3000); err != nil || ok {
		t.Fatalf("replay h1: ok=%v err=%v, want false", ok, err)
	}
	if ok, err := s.ConsumeRecoveryCode(ctx, userID+9999, h2, 3000); err != nil || ok {
		t.Fatalf("consume under wrong user: ok=%v err=%v, want false", ok, err)
	}
	// Regeneration replaces the set: h2 dies, new code lives.
	h3 := strings.Repeat("1", 64)
	if err := s.ReplaceRecoveryCodes(ctx, userID, []string{h3}, 4000); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ConsumeRecoveryCode(ctx, userID, h2, 5000); err != nil || ok {
		t.Fatalf("old code after replace: ok=%v err=%v, want false", ok, err)
	}
	if ok, err := s.ConsumeRecoveryCode(ctx, userID, h3, 5000); err != nil || !ok {
		t.Fatalf("new code after replace: ok=%v err=%v, want true", ok, err)
	}
	// Disable wipes codes too.
	if err := s.DisableMFA(ctx, userID); err != nil {
		t.Fatal(err)
	}
}
