package web

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"uppies/internal/alert"
	"uppies/internal/identity"
	"uppies/internal/store"
)

// fakeNoticeSMTP accepts repeated connections and forwards each DATA
// message to the channel.
func fakeNoticeSMTP(t *testing.T) (string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	received := make(chan string, 16)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				reply := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
				reply("220 test smtp")
				reader := bufio.NewReader(conn)
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					switch {
					case strings.HasPrefix(line, "DATA"):
						reply("354 continue")
						var message strings.Builder
						for {
							line, err = reader.ReadString('\n')
							if err != nil {
								return
							}
							if line == ".\r\n" {
								break
							}
							message.WriteString(line)
						}
						received <- message.String()
						reply("250 accepted")
					case strings.HasPrefix(line, "QUIT"):
						reply("221 bye")
						return
					default:
						reply("250 ok")
					}
				}
			}(conn)
		}
	}()
	return listener.Addr().String(), received
}

func nextMail(t *testing.T, email <-chan string) string {
	t.Helper()
	select {
	case got := <-email:
		return got
	default:
		t.Fatal("expected a security notice email, none arrived")
		return ""
	}
}

func TestSecurityNoticesOnPasswordAndEmailChanges(t *testing.T) {
	addr, email := fakeNoticeSMTP(t)
	s := newSiteWithMailer(t, Options{}, &alert.Mailer{Addr: addr, From: "uppies@example.test"})
	ctx := context.Background()
	if err := s.store.CreateUserWithRole(ctx, "sam", "sam@example.test", store.RoleEditor, hashPassword("initial-password"), 1); err != nil {
		t.Fatal(err)
	}
	samID, _, err := s.store.UserPasswordHash(ctx, "sam")
	if err != nil {
		t.Fatal(err)
	}
	// Admin sets sam's password (with step-up): sam is notified.
	form := url.Values{
		"password": {"admin-set-password"}, "confirmation": {"admin-set-password"},
		"current": {"correct-horse-battery"},
	}
	if resp := s.post(t, s.admin, "/admin/users/"+int64Path(samID)+"/password", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin set password: got %d, want 303", resp.StatusCode)
	}
	if got := nextMail(t, email); !strings.Contains(got, "Subject: Password changed") || !strings.Contains(got, "RCPT") && !strings.Contains(got, "To: sam@example.test") {
		t.Errorf("password-change notice wrong:\n%s", got)
	}
	// Admin changes sam's email: the OLD address is notified.
	update := url.Values{"username": {"sam"}, "email": {"sam@new.example.test"}, "role": {"editor"}}
	if resp := s.post(t, s.admin, "/admin/users/"+int64Path(samID), update, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("update user: got %d, want 303", resp.StatusCode)
	}
	got := nextMail(t, email)
	if !strings.Contains(got, "Subject: Email address changed") || !strings.Contains(got, "To: sam@example.test") {
		t.Errorf("email-change notice wrong (must go to old address):\n%s", got)
	}
}

func TestSecurityNoticesOnOIDCLinkAndUnlink(t *testing.T) {
	addr, email := fakeNoticeSMTP(t)
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "may",
			Email: "may@example.test", EmailVerified: true,
		},
		code: "auth-code",
	}
	s := newSiteWithMailer(t, Options{OIDC: provider}, &alert.Mailer{Addr: addr, From: "uppies@example.test"})
	setOIDCAllowedDomains(t, s, "example.test")
	// Give may an email address so notices have somewhere to go.
	users, err := s.store.Users(context.Background())
	if err != nil || len(users) != 1 {
		t.Fatalf("users: %d err=%v", len(users), err)
	}
	if err := s.store.UpdateUser(context.Background(), users[0].ID, "may", "may@example.test", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	resp := s.post(t, s.admin, "/admin/auth/oidc/link", url.Values{"current": {"correct-horse-battery"}}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("identity link start: got %d, want 303", resp.StatusCode)
	}
	callback, err := s.admin.Get(s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(provider.state))
	if err != nil {
		t.Fatal(err)
	}
	if err := callback.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if got := nextMail(t, email); !strings.Contains(got, "Subject: Identity linked") {
		t.Errorf("link notice wrong:\n%s", got)
	}
	resp = s.post(t, s.admin, "/admin/auth/oidc/unlink", url.Values{
		"issuer": {provider.identity.Issuer}, "subject": {provider.identity.Subject},
		"current": {"correct-horse-battery"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("identity unlink: got %d, want 303", resp.StatusCode)
	}
	if got := nextMail(t, email); !strings.Contains(got, "Subject: Identity unlinked") {
		t.Errorf("unlink notice wrong:\n%s", got)
	}
}
