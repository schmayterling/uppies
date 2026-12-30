package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestCreateOIDCUserLinksIdentityWithoutMergingLocalUsername(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	const email = "person@example.test"
	if err := s.CreateUser(ctx, email, "local-password-hash", 1); err != nil {
		t.Fatal(err)
	}
	localID, _, err := s.UserPasswordHash(ctx, email)
	if err != nil {
		t.Fatal(err)
	}

	const issuer, subject = "https://accounts.example.test", "subject-oidc"
	oidcID, err := s.CreateOIDCUser(ctx, email, issuer, subject, 2)
	if err != nil {
		t.Fatal(err)
	}
	if oidcID == localID {
		t.Fatalf("OIDC account was merged with local account %d", localID)
	}
	oidcUser, err := s.UserByID(ctx, oidcID)
	if err != nil || oidcUser.Role != RoleViewer || oidcUser.Email != email {
		t.Fatalf("new OIDC account = %+v, err=%v; want viewer with verified email", oidcUser, err)
	}
	if got, err := s.OIDCUser(ctx, issuer, subject); err != nil || got != oidcID {
		t.Fatalf("OIDC identity lookup: id=%d err=%v, want %d", got, err, oidcID)
	}
	if got, _, err := s.UserPasswordHash(ctx, email); err != nil || got != localID {
		t.Fatalf("local account changed: id=%d err=%v, want %d", got, err, localID)
	}
	users, err := s.Users(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var oidcUsername string
	for _, user := range users {
		if user.ID == oidcID {
			oidcUsername = user.Username
		}
	}
	if !strings.HasPrefix(oidcUsername, email+"~") || len(oidcUsername) > 64 {
		t.Fatalf("collision username = %q, want a bounded email-based suffix", oidcUsername)
	}

	// A repeated callback for the same identity reuses the already-created user.
	if got, err := s.CreateOIDCUser(ctx, email, issuer, subject, 3); err != nil || got != oidcID {
		t.Fatalf("repeated provisioning: id=%d err=%v, want %d", got, err, oidcID)
	}
	if hash, err := s.PasswordHashByID(ctx, oidcID); err != nil || hash != OIDCPasswordDisabledHash {
		t.Fatalf("OIDC-only password marker: hash=%q err=%v", hash, err)
	}
}

func TestOIDCUsernameCandidateProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		email := rapid.String().Draw(t, "email")
		if email == "" {
			email = "person@example.test"
		}
		attempt := rapid.IntRange(0, 100).Draw(t, "collision")
		username := oidcUsernameCandidate(email,
			"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			attempt)
		if username == "" || len(username) > 64 || !utf8.ValidString(username) {
			t.Fatalf("invalid OIDC username candidate %q (len %d)", username, len(username))
		}
		if attempt == 0 && len(email) <= 64 && username != email {
			t.Fatalf("short email username changed: got %q, want %q", username, email)
		}
	})
}

func TestOIDCIdentityLinkLookupAndUnlink(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.CreateUser(ctx, "first", "hash", 1); err != nil {
		t.Fatal(err)
	}
	userID, _, err := s.UserPasswordHash(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateUser(ctx, "second", "hash", 1); err != nil {
		t.Fatal(err)
	}
	otherID, _, err := s.UserPasswordHash(ctx, "second")
	if err != nil {
		t.Fatal(err)
	}

	const issuer = "https://accounts.example.test"
	if err := s.LinkOIDCIdentity(ctx, userID, issuer, "subject-1", "first@example.test", 10); err != nil {
		t.Fatal(err)
	}
	if got, err := s.OIDCUser(ctx, issuer, "subject-1"); err != nil || got != userID {
		t.Fatalf("OIDC account lookup: user=%d err=%v, want %d", got, err, userID)
	}
	if err := s.LinkOIDCIdentity(ctx, userID, issuer, "subject-1", "updated@example.test", 20); err != nil {
		t.Fatalf("re-linking the same identity: %v", err)
	}
	if err := s.LinkOIDCIdentity(ctx, otherID, issuer, "subject-1", "", 20); !errors.Is(err, ErrOIDCIdentityInUse) {
		t.Fatalf("identity linked to another user: %v", err)
	}
	if err := s.LinkOIDCIdentity(ctx, userID, issuer, "subject-2", "", 20); !errors.Is(err, ErrOIDCIdentityInUse) {
		t.Fatalf("second identity from the same issuer: %v", err)
	}

	identities, err := s.OIDCIdentities(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(identities) != 1 || identities[0].Issuer != issuer ||
		identities[0].Subject != "subject-1" || identities[0].Email != "updated@example.test" ||
		identities[0].LinkedAtMs != 10 {
		t.Fatalf("linked identities: %+v", identities)
	}
	if err := s.UnlinkOIDCIdentity(ctx, otherID, issuer, "subject-1", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unlink another user's identity: %v", err)
	}
	if err := s.UnlinkOIDCIdentity(ctx, userID, issuer, "subject-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OIDCUser(ctx, issuer, "subject-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("identity after unlink: %v", err)
	}
}

func TestOIDCTransactionsAreSingleUseAndExpire(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	record := OIDCTransaction{
		Nonce: "nonce", Verifier: strings.Repeat("v", 43),
		ReturnTo: "/admin", ExpiresAt: 2_000,
	}
	if err := s.SaveOIDCTransaction(ctx, strings.Repeat("a", 64), record, 1_000); err != nil {
		t.Fatal(err)
	}
	got, err := s.ConsumeOIDCTransaction(ctx, strings.Repeat("a", 64), 1_999)
	want := record
	want.Action = "link" // unset actions persist as the default link flow
	if err != nil || got != want {
		t.Fatalf("consumed transaction: got %+v err=%v, want %+v", got, err, want)
	}
	if _, err := s.ConsumeOIDCTransaction(ctx, strings.Repeat("a", 64), 1_999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replayed transaction: %v", err)
	}

	record.ExpiresAt = 2_000
	if err := s.SaveOIDCTransaction(ctx, strings.Repeat("b", 64), record, 1_000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeOIDCTransaction(ctx, strings.Repeat("b", 64), 2_000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired transaction: %v", err)
	}
}

func TestOIDCMigrationKeepsExistingUsersAndSessions(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "uppies.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, strings.Join(migrations[:26], "\n")+
		"\npragma user_version = 26;\n"+
		"insert into users (id, username, password_hash, created_at_ms) values (7, 'existing', 'hash', 1);\n"+
		"insert into sessions (token_hash, user_id, expires_at_ms) values ('old-session', 7, 5000);"); err != nil {
		_ = old.Close()
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if userID, _, err := s.UserPasswordHash(ctx, "existing"); err != nil || userID != 7 {
		t.Fatalf("existing user after OIDC migration: id=%d err=%v", userID, err)
	}
	existing, err := s.UserByID(ctx, 7)
	if err != nil || existing.Role != RoleAdmin || existing.Email != "" {
		t.Fatalf("existing account role after upgrade = %+v err=%v; want admin", existing, err)
	}
	if userID, err := s.SessionUser(ctx, "old-session", 4_999); err != nil || userID != 7 {
		t.Fatalf("existing session after OIDC migration: id=%d err=%v", userID, err)
	}
}

func TestLegacyAuthSchemaRebasesOverUpstreamMigrations(t *testing.T) {
	ctx := context.Background()
	for _, legacyVersion := range []int{27, 28} {
		t.Run(strconv.Itoa(legacyVersion), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "uppies.db")
			old, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := old.ExecContext(ctx, strings.Join(migrations[:26], "\n")+"\npragma user_version = 26;"); err != nil {
				t.Fatal(err)
			}
			if _, err := old.ExecContext(ctx,
				"insert into users (id, username, password_hash, created_at_ms) values (7, 'existing', 'hash', 1)"); err != nil {
				t.Fatal(err)
			}
			if _, err := old.ExecContext(ctx,
				"insert into sessions (token_hash, user_id, expires_at_ms) values ('old-session', 7, 5000)"); err != nil {
				t.Fatal(err)
			}
			if _, err := old.ExecContext(ctx, migrations[39]); err != nil {
				t.Fatal(err)
			}
			if _, err := old.ExecContext(ctx, `
				insert into oidc_identities (identity_hash, issuer_hash, issuer, subject, user_id, email, linked_at_ms)
				values (?, ?, ?, ?, ?, ?, ?)`,
				oidcIdentityHash("https://issuer.example.test", "subject"),
				oidcIssuerHash("https://issuer.example.test"), "https://issuer.example.test",
				"subject", 7, "existing@example.test", 1); err != nil {
				t.Fatal(err)
			}
			if legacyVersion == 28 {
				if _, err := old.ExecContext(ctx, migrations[40]); err != nil {
					t.Fatal(err)
				}
			}
			versionSQL := "pragma user_version = 27"
			if legacyVersion == 28 {
				versionSQL = "pragma user_version = 28"
			}
			if _, err := old.ExecContext(ctx, versionSQL); err != nil {
				t.Fatal(err)
			}
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}

			s, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			if userID, err := s.OIDCUser(ctx, "https://issuer.example.test", "subject"); err != nil || userID != 7 {
				t.Fatalf("legacy linked identity: user=%d err=%v", userID, err)
			}
			if userID, err := s.SessionUser(ctx, "old-session", 4_999); err != nil || userID != 7 {
				t.Fatalf("legacy session: user=%d err=%v", userID, err)
			}
			user, err := s.UserByID(ctx, 7)
			if err != nil || user.Role != RoleAdmin || user.Email != "" {
				t.Fatalf("legacy user: %+v err=%v; want admin role", user, err)
			}
			if s.schema != len(migrations) {
				t.Fatalf("legacy schema version = %d, want %d", s.schema, len(migrations))
			}
		})
	}
}

func TestUnlinkOIDCIdentityRevokesOtherSessions(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.CreateUser(ctx, "unlinker", "hash", 1); err != nil {
		t.Fatal(err)
	}
	userID, _, err := s.UserPasswordHash(ctx, "unlinker")
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://accounts.example.test"
	if err := s.LinkOIDCIdentity(ctx, userID, issuer, "subject-9", "", 10); err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"keep-hash", "other-hash"} {
		if err := s.CreateSession(ctx, hash, userID, 1, 100000); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.UnlinkOIDCIdentity(ctx, userID, issuer, "subject-9", "keep-hash"); err != nil {
		t.Fatal(err)
	}
	if id, err := s.SessionUser(ctx, "keep-hash", 2000); id != userID || err != nil {
		t.Fatalf("acting session after unlink: user=%d err=%v, want live", id, err)
	}
	if _, err := s.SessionUser(ctx, "other-hash", 2000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other session after unlink: err=%v, want revoked", err)
	}
	// A failed unlink (identity already gone) must leave sessions intact.
	if err := s.UnlinkOIDCIdentity(ctx, userID, issuer, "subject-9", "keep-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second unlink: err=%v, want ErrNotFound", err)
	}
	if id, err := s.SessionUser(ctx, "keep-hash", 3000); id != userID || err != nil {
		t.Fatalf("acting session after failed unlink: user=%d err=%v, want live", id, err)
	}
}
