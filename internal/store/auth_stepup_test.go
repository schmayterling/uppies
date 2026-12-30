package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestLoginAttemptsLiveProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		failures := rapid.IntRange(0, 20).Draw(t, "failures")
		windowStart := rapid.Int64Range(0, 1<<62).Draw(t, "window_start")
		now := rapid.Int64Range(0, 1<<62).Draw(t, "now")
		limit := rapid.IntRange(1, 10).Draw(t, "limit")
		live := loginAttemptsLive(failures, windowStart, now, limit)
		if failures >= limit && now >= windowStart && now-windowStart < loginAttemptWindowMs && !live {
			t.Fatalf("failures=%d window_start=%d now=%d limit=%d must block", failures, windowStart, now, limit)
		}
		if failures < limit && live {
			t.Fatalf("failures=%d below limit=%d must not block", failures, limit)
		}
		if now >= windowStart && now-windowStart >= loginAttemptWindowMs && live {
			t.Fatalf("window expired (start=%d now=%d) must not block", windowStart, now)
		}
	})
}

func TestPersistedLoginAttemptCounters(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	const t0 = int64(1_700_000_000_000)
	for i := 0; i < 4; i++ {
		if err := s.RecordLoginFailure(ctx, "acct:may", t0+int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	if blocked, err := s.LoginAttemptBlocked(ctx, "acct:may", t0+100, 5); err != nil || blocked {
		t.Fatalf("4 failures: blocked=%v err=%v, want false", blocked, err)
	}
	if err := s.RecordLoginFailure(ctx, "acct:may", t0+100); err != nil {
		t.Fatal(err)
	}
	if blocked, err := s.LoginAttemptBlocked(ctx, "acct:may", t0+200, 5); err != nil || !blocked {
		t.Fatalf("5 failures: blocked=%v err=%v, want true", blocked, err)
	}
	// A different account key is independent.
	if blocked, err := s.LoginAttemptBlocked(ctx, "acct:other", t0+200, 5); err != nil || blocked {
		t.Fatalf("other account: blocked=%v err=%v, want false", blocked, err)
	}
	// After the window, the counter no longer blocks and the next
	// failure starts a fresh window.
	after := t0 + loginAttemptWindowMs + 1000
	if blocked, _ := s.LoginAttemptBlocked(ctx, "acct:may", after, 5); blocked {
		t.Fatal("still blocked after window expiry")
	}
	if err := s.RecordLoginFailure(ctx, "acct:may", after); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := s.LoginAttemptBlocked(ctx, "acct:may", after+10, 5); blocked {
		t.Fatal("fresh window with 1 failure must not block")
	}
	// Reset clears.
	if err := s.ResetLoginFailures(ctx, "acct:may"); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := s.LoginAttemptBlocked(ctx, "acct:may", after+10, 5); blocked {
		t.Fatal("reset counter still blocks")
	}
}

func TestPendingEmailLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	userID := mfaTestUser(t, s)
	hash := strings.Repeat("a", 64)
	if err := s.SetPendingEmail(ctx, userID, "new@example.test", hash, 5000); err != nil {
		t.Fatal(err)
	}
	user, err := s.UserByID(ctx, userID)
	if err != nil || user.Email != "" {
		t.Fatalf("live email before confirm: %+v err=%v, want unchanged empty", user, err)
	}
	if _, _, err := s.ConfirmPendingEmail(ctx, strings.Repeat("b", 64), 2000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong token: err=%v, want ErrNotFound", err)
	}
	if _, _, err := s.ConfirmPendingEmail(ctx, hash, 6000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired token: err=%v, want ErrNotFound", err)
	}
	if err := s.SetPendingEmail(ctx, userID, "new@example.test", hash, 9000); err != nil {
		t.Fatal(err)
	}
	id, previous, err := s.ConfirmPendingEmail(ctx, hash, 7000)
	if err != nil || id != userID {
		t.Fatalf("confirm: id=%d err=%v", id, err)
	}
	_ = previous
	user, err = s.UserByID(ctx, userID)
	if err != nil || user.Email != "new@example.test" {
		t.Fatalf("live email after confirm: %+v err=%v, want new address", user, err)
	}
	// Token is single-use (cleared on confirm).
	if _, _, err := s.ConfirmPendingEmail(ctx, hash, 7000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reused token: err=%v, want ErrNotFound", err)
	}
	// Clear discards a pending change.
	if err := s.SetPendingEmail(ctx, userID, "third@example.test", hash, 20000); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearPendingEmail(ctx, userID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ConfirmPendingEmail(ctx, hash, 15000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cleared pending confirm: err=%v, want ErrNotFound", err)
	}
}

func TestAuthStepUpSingleUse(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	userID := mfaTestUser(t, s)
	otherID := userID + 9999
	hash := strings.Repeat("c", 64)
	if err := s.CreateAuthStepUp(ctx, userID, hash, 5000, 1000); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ConsumeAuthStepUp(ctx, otherID, hash, 2000); err != nil || ok {
		t.Fatalf("wrong user consume: ok=%v err=%v, want false", ok, err)
	}
	if ok, err := s.ConsumeAuthStepUp(ctx, userID, hash, 2000); err != nil || !ok {
		t.Fatalf("consume: ok=%v err=%v, want true", ok, err)
	}
	if ok, err := s.ConsumeAuthStepUp(ctx, userID, hash, 2000); err != nil || ok {
		t.Fatalf("replay consume: ok=%v err=%v, want false", ok, err)
	}
	if err := s.CreateAuthStepUp(ctx, userID, hash, 5000, 1000); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ConsumeAuthStepUp(ctx, userID, hash, 6000); err != nil || ok {
		t.Fatalf("expired consume: ok=%v err=%v, want false", ok, err)
	}
}

func TestOIDCTransactionActionRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	userID := mfaTestUser(t, s)
	record := OIDCTransaction{
		Nonce: "nonce", Verifier: strings.Repeat("v", 43), UserID: userID,
		ReturnTo: "/admin/profile", ExpiresAt: 999999,
		Action: "unlink", TargetIssuer: "https://idp.example.test", TargetSubject: "subject-1",
	}
	stateHash := strings.Repeat("e", 64)
	if err := s.SaveOIDCTransaction(ctx, stateHash, record, 1000); err != nil {
		t.Fatal(err)
	}
	got, err := s.ConsumeOIDCTransaction(ctx, stateHash, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if got.Action != "unlink" || got.TargetIssuer != record.TargetIssuer || got.TargetSubject != record.TargetSubject {
		t.Fatalf("transaction action fields: %+v", got)
	}
	// Default action is link when unset.
	record.Action = ""
	state2 := strings.Repeat("f", 64)
	if err := s.SaveOIDCTransaction(ctx, state2, record, 1000); err != nil {
		t.Fatal(err)
	}
	got, err = s.ConsumeOIDCTransaction(ctx, state2, 2000)
	if err != nil || got.Action != "link" {
		t.Fatalf("default action: %q err=%v, want link", got.Action, err)
	}
}
