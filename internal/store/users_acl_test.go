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
	if err != nil || admin.Role != RoleAdmin || admin.Email != "" || admin.Theme != "auto" || admin.AccentHue != 200 {
		t.Fatalf("setup account = %+v, err=%v; want admin with no email and default appearance", admin, err)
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

func TestCannotRemoveOrDemoteTheLastAdministrator(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.CreateFirstUser(ctx, "admin", "hash", 1); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateUserWithRole(ctx, "viewer", "", RoleViewer, "hash", 2); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUser(ctx, 1, "admin", "", RoleEditor); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote the only admin: %v, want ErrLastAdmin", err)
	}
	if err := s.DeleteUser(ctx, 1); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete the only admin: %v, want ErrLastAdmin", err)
	}
	if err := s.UpdateUser(ctx, 2, "viewer", "", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUser(ctx, 1, "admin", "", RoleEditor); err != nil {
		t.Fatalf("demote an admin when another admin remains: %v", err)
	}
	if err := s.DeleteUser(ctx, 2); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete the remaining admin: %v, want ErrLastAdmin", err)
	}
}

func TestUserAppearanceIsAccountScoped(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	created, err := s.CreateFirstUser(ctx, "admin", "hash", 1)
	if err != nil || !created {
		t.Fatalf("create admin = %t, err=%v", created, err)
	}
	adminID, _, err := s.UserPasswordHash(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateUserWithRole(ctx, "viewer", "", RoleViewer, "hash", 2); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUserAppearance(ctx, adminID, "dark", 25); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUserAppearance(ctx, 2, "light", 330); err != nil {
		t.Fatal(err)
	}
	admin, err := s.UserByID(ctx, adminID)
	if err != nil || admin.Theme != "dark" || admin.AccentHue != 25 {
		t.Fatalf("admin appearance = %+v, err=%v; want dark, hue 25", admin, err)
	}
	viewer, err := s.UserByID(ctx, 2)
	if err != nil || viewer.Theme != "light" || viewer.AccentHue != 330 {
		t.Fatalf("viewer appearance = %+v, err=%v; want light, hue 330", viewer, err)
	}
	if err := s.UpdateUserAppearance(ctx, adminID, "sepia", 25); err == nil {
		t.Fatal("invalid theme was accepted")
	}
	if err := s.UpdateUserAppearance(ctx, adminID, "dark", 361); err == nil {
		t.Fatal("invalid accent hue was accepted")
	}
	if err := s.UpdateUserAppearance(ctx, 999, "dark", 200); !errors.Is(err, ErrNotFound) {
		t.Fatalf("appearance update for missing user: %v", err)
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
	if valid, err := s.HasValidPasswordReset(ctx, token, 1_999); err != nil || !valid {
		t.Fatalf("live reset token: valid=%t err=%v", valid, err)
	}
	if valid, err := s.HasValidPasswordReset(ctx, token, 2_000); err != nil || valid {
		t.Fatalf("expired reset token: valid=%t err=%v", valid, err)
	}
	if err := s.ConsumePasswordReset(ctx, token, "reset-hash", 1_999); err != nil {
		t.Fatal(err)
	}
	if valid, err := s.HasValidPasswordReset(ctx, token, 1_999); err != nil || valid {
		t.Fatalf("consumed reset token remains valid: valid=%t err=%v", valid, err)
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
