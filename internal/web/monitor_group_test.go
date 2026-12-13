package web

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"uppies/internal/store"
)

// postMonitorForm posts the monitor form and returns the status and the page.
func postMonitorForm(t *testing.T, s *site, path string, form url.Values) (int, string) {
	t.Helper()
	resp, err := s.admin.PostForm(s.server.URL+path, form)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestGroupMonitorsInTheForm(t *testing.T) {
	s := newSite(t)
	ctx := t.Context()
	settings := store.Monitor{IntervalS: 60, TimeoutMs: 5000, RetryIntervalS: 20, RecoveryChecks: 1}
	api, db := settings, settings
	api.Name, api.Kind, api.Target = "api", "http", "https://api.example.test"
	db.Name, db.Kind, db.Target = "db", "tcp", "db.example.test:5432"
	for _, m := range []store.Monitor{api, db} {
		if _, err := s.store.CreateMonitor(ctx, m, 1); err != nil {
			t.Fatal(err)
		}
	}
	form := url.Values{
		"name": {"backend"}, "kind": {"group"}, "target": {""}, "member": {"1", "2"}, "group_rule": {"all"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"0"}, "retry_interval_s": {"20"}, "recovery_checks": {"1"},
	}
	if status, _ := postMonitorForm(t, s, "/admin/monitors", form); status != http.StatusSeeOther {
		t.Fatalf("create a group: got %d, want 303", status)
	}
	group, err := s.store.Monitor(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if group.Kind != "group" || group.Target != "group" || group.GroupRule != "all" || !slices.Equal(group.MemberIDs, []int64{1, 2}) {
		t.Fatalf("saved group: kind %q, target %q, rule %q, members %v", group.Kind, group.Target, group.GroupRule, group.MemberIDs)
	}
	if status, _ := s.get(t, s.admin, "/admin/monitors/3"); status != http.StatusOK {
		t.Fatalf("show the group's form: got %d, want 200", status)
	}

	t.Run("a group is refused as a member", func(t *testing.T) {
		nested := url.Values{}
		maps.Copy(nested, form)
		nested.Set("name", "outer")
		nested["member"] = []string{"1", "3"}
		status, body := postMonitorForm(t, s, "/admin/monitors", nested)
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, "choose existing monitors that are not groups.") {
			t.Fatalf("got %d, want 422 with the member problem", status)
		}
	})
	t.Run("a member cannot become a group", func(t *testing.T) {
		member := url.Values{}
		maps.Copy(member, form)
		member.Set("name", "api")
		member.Del("member")
		status, body := postMonitorForm(t, s, "/admin/monitors/1", member)
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, "remove this monitor from all its groups before changing its type to group.") {
			t.Fatalf("got %d, want 422 with the kind problem", status)
		}
	})
	t.Run("changing the kind clears the members", func(t *testing.T) {
		changed := url.Values{}
		maps.Copy(changed, form)
		changed.Set("kind", "tcp")
		changed.Set("target", "backend.example.test:443")
		if status, _ := postMonitorForm(t, s, "/admin/monitors/3", changed); status != http.StatusSeeOther {
			t.Fatalf("change the group to tcp: got %d, want 303", status)
		}
		m, err := s.store.Monitor(ctx, 3)
		if err != nil {
			t.Fatal(err)
		}
		if m.Kind != "tcp" || m.GroupRule != "any" || len(m.MemberIDs) != 0 {
			t.Fatalf("changed monitor: kind %q, rule %q, members %v", m.Kind, m.GroupRule, m.MemberIDs)
		}
	})
}

func TestGroupMonitorsInTheAPI(t *testing.T) {
	s := newSite(t)
	token := createAPIToken(t, s, "monitors:read", "monitors:create", "monitors:update", "monitors:delete")
	create := func(body string) string {
		t.Helper()
		loc, _ := s.api(t, http.MethodPost, "/monitors", token, body, http.StatusCreated)
		return strings.TrimPrefix(loc.Get("Location"), "/api/v1")
	}
	read := func(path string) (got struct {
		Kind      string   `json:"kind"`
		GroupRule string   `json:"group_rule"`
		MemberIDs []string `json:"member_ids"`
	}) {
		t.Helper()
		_, body := s.api(t, http.MethodGet, path, token, "", http.StatusOK)
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	create(`{"name":"api","kind":"http","target":"https://api.example.test"}`)
	db := create(`{"name":"db","kind":"tcp","target":"db.example.test:5432"}`)
	group := create(`{"name":"backend","kind":"group","group_rule":"all","member_ids":["1","2"]}`)
	if got := read(group); got.Kind != "group" || got.GroupRule != "all" || !slices.Equal(got.MemberIDs, []string{"1", "2"}) {
		t.Fatalf("created group: %+v", got)
	}

	for _, tc := range []struct {
		name, method, path, body, field string
	}{
		{"a group as member", http.MethodPost, "/monitors", `{"name":"outer","kind":"group","member_ids":["3"]}`, "member_ids"},
		{"the group in itself", http.MethodPatch, group, `{"member_ids":["1","3"]}`, "member_ids"},
		{"a missing member", http.MethodPatch, group, `{"member_ids":["99"]}`, "member_ids"},
		{"repeated members", http.MethodPatch, group, `{"member_ids":["1","1"]}`, "member_ids"},
		{"members of a non-group", http.MethodPost, "/monitors", `{"name":"web","kind":"http","target":"https://web.example.test","member_ids":["1"]}`, "member_ids"},
		{"a rule on a non-group", http.MethodPatch, db, `{"group_rule":"all"}`, "group_rule"},
		{"a member made a group", http.MethodPatch, "/monitors/1", `{"kind":"group"}`, "kind"},
		{"a target on a group", http.MethodPatch, group, `{"target":"db.example.test:5432"}`, "target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, body := s.api(t, tc.method, tc.path, token, tc.body, http.StatusUnprocessableEntity)
			if !strings.Contains(body, `"code":"invalid_field"`) || !strings.Contains(body, `"field":"`+tc.field+`"`) {
				t.Fatalf("got %s, want invalid_field on %s", body, tc.field)
			}
		})
	}

	s.api(t, http.MethodDelete, db, token, "", http.StatusNoContent)
	if got := read(group); !slices.Equal(got.MemberIDs, []string{"1"}) {
		t.Fatalf("members after deleting db: %v", got.MemberIDs)
	}
	s.api(t, http.MethodPatch, group, token, `{"kind":"tcp","target":"backend.example.test:443"}`, http.StatusNoContent)
	if got := read(group); got.Kind != "tcp" || got.GroupRule != "any" || len(got.MemberIDs) != 0 {
		t.Fatalf("group changed to tcp: %+v", got)
	}
	if got := read("/monitors/1"); got.GroupRule != "any" || got.MemberIDs == nil || len(got.MemberIDs) != 0 {
		t.Fatalf("a non-group monitor reads as %+v, want rule any and an empty member list", got)
	}
}
