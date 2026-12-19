package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"uppies/internal/store"
)

func TestAPITokenManagementNeedsAnAdminSessionAndSameOrigin(t *testing.T) {
	site := newSite(t)

	status, _ := site.get(t, site.anonymous, "/admin/api-tokens")
	if status != http.StatusSeeOther {
		t.Fatalf("token list without admin session: got %d, want 303", status)
	}

	form := url.Values{"name": {"CI"}, "lifetime": {"30"}}
	if resp := site.post(t, site.anonymous, "/admin/api-tokens", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create without admin session: got %d, want 303", resp.StatusCode)
	}

	foreignOrigin := http.Header{"Origin": {"https://example.net"}, "Sec-Fetch-Site": {"cross-site"}}
	if resp := site.post(t, site.admin, "/admin/api-tokens", form, foreignOrigin); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin create: got %d, want 403", resp.StatusCode)
	}
	if resp := site.post(t, site.admin, "/admin/api-tokens/1/permissions", form, foreignOrigin); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin permission change: got %d, want 403", resp.StatusCode)
	}
	if resp := site.post(t, site.admin, "/admin/api-tokens/1/revoke", nil, foreignOrigin); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin revoke: got %d, want 403", resp.StatusCode)
	}
}

func createAPIToken(t *testing.T, site *site, permissions ...string) string {
	t.Helper()
	form := url.Values{"name": {"CI"}, "lifetime": {"30"}, "permission": permissions, "current": {"correct-horse-battery"}}
	resp, err := site.admin.PostForm(site.server.URL+"/admin/api-tokens", form)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("create token: got %d and cache-control %q, want 201 and no-store", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	_, rest, ok := strings.Cut(string(body), "<code>")
	token, _, closed := strings.Cut(rest, "</code>")
	if !ok || !closed || !strings.HasPrefix(token, "uppies_") || len(token) != len("uppies_")+64 {
		t.Fatal("create token: expected the new credential in the response")
	}
	return token
}

func TestAPITokenSecretIsShownOnlyAfterCreation(t *testing.T) {
	site := newSite(t)
	form := url.Values{"name": {"CI"}, "lifetime": {"90"}, "permission": {"monitors:*", "monitors:read"}}
	resp, err := site.admin.PostForm(site.server.URL+"/admin/api-tokens", form)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("create with unknown permission: got %d, want 422", resp.StatusCode)
	}
	for _, want := range []string{
		`<dialog id="new-token" aria-labelledby="new-token-heading" data-open-on-load>`,
		`<option value="90" selected>`,
		`value="monitors:read" checked`,
		`id="token-name" name="name" value="CI"`,
	} {
		if !strings.Contains(string(rendered), want) {
			t.Errorf("create token error is missing %s", want)
		}
	}
	token := createAPIToken(t, site)
	status, body := site.get(t, site.admin, "/admin/api-tokens/1")
	if status != http.StatusOK || !strings.Contains(body, "CI") || strings.Contains(body, token) {
		t.Fatalf("read token metadata: got %d, want 200 with name and without the credential", status)
	}
	if strings.Contains(body, " checked") {
		t.Fatal("creating a token with zero selections granted a permission")
	}
	status, body = site.get(t, site.admin, "/admin/api-tokens")
	if status != http.StatusOK || strings.Contains(body, token) {
		t.Fatalf("list tokens: got %d, want 200 without the credential", status)
	}
}

func TestAPITokenAdministrationRequiresStepUp(t *testing.T) {
	site := newSite(t)

	// Create without/with wrong current password mints nothing.
	for _, current := range []string{"", "wrong-password-value"} {
		form := url.Values{"name": {"CI"}, "lifetime": {"30"}, "permission": {"monitors:read"}, "current": {current}}
		if resp := site.post(t, site.admin, "/admin/api-tokens", form, nil); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("create token current=%q: got %d, want 422", current, resp.StatusCode)
		}
	}
	if tokens, err := site.store.APITokens(context.Background()); err != nil || len(tokens) != 0 {
		t.Fatalf("tokens after refused creates: %d err=%v, want 0", len(tokens), err)
	}
	token := createAPIToken(t, site, monitorsRead)
	tokens, err := site.store.APITokens(context.Background())
	if err != nil || len(tokens) != 1 {
		t.Fatalf("tokens: %d err=%v, want 1", len(tokens), err)
	}
	id := tokens[0].ID

	// Permission change without step-up leaves grants untouched.
	form := url.Values{"permission": {"monitors:create"}}
	if resp := site.post(t, site.admin, fmt.Sprintf("/admin/api-tokens/%d/permissions", id), form, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("permissions without current: got %d, want 422", resp.StatusCode)
	}
	if _, grants, err := site.store.APIToken(context.Background(), id); err != nil || len(grants) != 1 || grants[0] != monitorsRead {
		t.Fatalf("grants after refused edit: %v err=%v, want unchanged", grants, err)
	}

	// Revoke without step-up keeps the token live.
	if resp := site.post(t, site.admin, fmt.Sprintf("/admin/api-tokens/%d/revoke", id), url.Values{}, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("revoke without current: got %d, want 422", resp.StatusCode)
	}
	if ok, err := site.store.APITokenAllows(context.Background(), hashToken(token), monitorsRead, time.Now().UnixMilli()); !ok || err != nil {
		t.Fatalf("token after refused revoke: allowed=%v err=%v, want live", ok, err)
	}

	// With the correct current password the revocation goes through.
	if resp := site.post(t, site.admin, fmt.Sprintf("/admin/api-tokens/%d/revoke", id),
		url.Values{"current": {"correct-horse-battery"}}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("revoke with current: got %d, want 303", resp.StatusCode)
	}
	if ok, err := site.store.APITokenAllows(context.Background(), hashToken(token), monitorsRead, time.Now().UnixMilli()); ok || !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("token after revoke: allowed=%v err=%v, want revoked", ok, err)
	}
}
