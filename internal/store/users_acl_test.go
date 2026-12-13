package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestUserRolesAndProfileFields(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.CreateFirstUser(ctx, "initial", "hash", 1); err != nil {
		t.Fatal(err)
	}
	admin, err := s.UserByID(ctx, 1)
	if err != nil || admin.Role != RoleAdmin || admin.Email != "" {
		t.Fatalf("setup account = %+v, err=%v; want admin with no email", admin, err)
	}
	if err := s.CreateUserWithRole(ctx, "sam", "sam@example.test", RoleViewer, "hash", 2); err != nil {
		t.Fatal(err)
	}
	viewer, err := s.UserByID(ctx, 2)
	if err != nil || viewer.Role != RoleViewer || viewer.Email != "sam@example.test" {
		t.Fatalf("new viewer = %+v, err=%v", viewer, err)
	}
	if err := s.UpdateUser(ctx, viewer.ID, "samuel", "new@example.test", RoleEditor); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUserProfile(ctx, viewer.ID, "sammy"); err != nil {
		t.Fatal(err)
	}
	got, err := s.UserByID(ctx, viewer.ID)
	if err != nil || got.Username != "sammy" || got.Email != "new@example.test" || got.Role != RoleEditor {
		t.Fatalf("profile update changed admin-managed fields: got %+v err=%v", got, err)
	}
	if err := s.CreateUserWithRole(ctx, "bad-role", "", "owner", "hash", 3); err == nil {
		t.Fatal("invalid role was accepted")
	}
}

func TestPasswordResetIsOneTimeExpiresAndRevokesSessions(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.CreateFirstUser(ctx, "may", "old-hash", 1); err != nil {
		t.Fatal(err)
	}
	userID, _, err := s.UserPasswordHash(ctx, "may")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, "old-session", userID, 1, 10_000); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 64)
	if err := s.CreatePasswordReset(ctx, userID, token, 2_000, 1_000); err != nil {
		t.Fatal(err)
	}
	if err := s.ConsumePasswordReset(ctx, token, "reset-hash", 1_999); err != nil {
		t.Fatal(err)
	}
	if _, hash, err := s.UserPasswordHash(ctx, "may"); err != nil || hash != "reset-hash" {
		t.Fatalf("reset password hash = %q, err=%v", hash, err)
	}
	if _, err := s.SessionUser(ctx, "old-session", 1_999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("password reset preserved old session: %v", err)
	}
	if err := s.ConsumePasswordReset(ctx, token, "replay-hash", 1_999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replayed reset token: %v", err)
	}
	expired := strings.Repeat("b", 64)
	if err := s.CreatePasswordReset(ctx, userID, expired, 2_000, 1_000); err != nil {
		t.Fatal(err)
	}
	if err := s.ConsumePasswordReset(ctx, expired, "expired-hash", 2_000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired reset token: %v", err)
	}
	revoked := strings.Repeat("c", 64)
	if err := s.CreatePasswordReset(ctx, userID, revoked, 3_000, 1_000); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserPassword(ctx, userID, "admin-set-hash"); err != nil {
		t.Fatal(err)
	}
	if err := s.ConsumePasswordReset(ctx, revoked, "replay-hash", 1_999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("admin password change preserved reset token: %v", err)
	}
}
