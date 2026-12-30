package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func history(t *testing.T) func(...string) string {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GIT_TEMPLATE_DIR", t.TempDir())
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY"} {
		if _, set := os.LookupEnv(name); set {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "user.email", "release@example.invalid")
	git("config", "user.name", "Release test")
	git("commit", "--allow-empty", "-m", "Initial release")
	return git
}

func TestVersionsAndHistory(t *testing.T) {
	git := history(t)
	cfg := inputs{Event: "schedule", Bump: "minor", Version: "2.0.0^", Force: true, Run: "15.1"}
	day := time.Date(2026, 12, 31, 2, 0, 0, 0, time.FixedZone("Manila", 8*3600))
	prepare := func() plan {
		t.Helper()
		p, err := prepareRelease(t.Context(), cfg, day)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := prepare()
	if first.Beta != "1.0.0" || !first.Changed || first.Force || first.Requested {
		t.Fatalf("first scheduled release: %+v", first)
	}
	for _, tag := range []string{"v1.0.9", "v1.0.10", "v01.2.3", "v2.0.0-rc.1", "beta", "nightly"} {
		git("tag", tag)
	}
	latest := prepare()
	if latest.Beta != "1.0.11" || latest.Changed {
		t.Fatalf("latest: %+v", latest)
	}
	if latest.NightlyTag != "nightly-2026-12-30-"+latest.SHA[:7]+"-15-1" ||
		latest.NightlyVersion != "1.0.11-nightly.20261230.g"+latest.SHA[:7]+".15.1" {
		t.Fatalf("nightly identity: %+v", latest)
	}
	cfg.Run = "15.2"
	if prepare().NightlyTag == latest.NightlyTag {
		t.Fatal("reused a nightly on rerun")
	}
	git("commit", "--allow-empty", "-m", "First change")
	previous := prepare()
	git("tag", previous.NightlyTag)
	git("commit", "--allow-empty", "-m", "Second change")
	cfg = inputs{Event: "workflow_dispatch", Bump: "minor", Run: "16.1"}
	minor := prepare()
	if minor.Beta != "1.1.0" || !minor.Changed {
		t.Fatalf("minor: %+v", minor)
	}
	cfg.Version = "2.3.4^"
	forced := prepare()
	if forced.Beta != "2.3.4" || !forced.Force || !forced.Requested {
		t.Fatalf("exact: %+v", forced)
	}
	for _, tc := range []struct {
		channel, baseline string
		first             bool
	}{
		{"beta", "v1.0.10", true}, {"nightly", previous.NightlyTag, false},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			base, commits, err := changelog(t.Context(), tc.channel, minor.SHA)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(base, tc.baseline) || !strings.Contains(commits, "Second change") ||
				strings.Contains(commits, "First change") != tc.first || strings.Contains(commits, "Initial release") {
				t.Fatalf("base %s, commits %s", base, commits)
			}
		})
	}
}

func TestRejectInvalidSelection(t *testing.T) {
	git := history(t)
	git("tag", "v1.0.0")
	for _, version := range []string{"1.0.0", "1.2", "v1.2.3", "01.2.3", "1.0.00", "1.2.3-rc.1",
		"1.2.3+meta", "1.2.3^^", "^", " 1.2.3", "1.2.3\n", "1.2.3\nforce=true", "$(date)"} {
		t.Run(version, func(t *testing.T) {
			cfg := inputs{Event: "workflow_dispatch", Bump: "patch", Version: version, Run: "1.1"}
			if _, err := prepareRelease(t.Context(), cfg, time.Now()); err == nil {
				t.Fatalf("accepted %q", version)
			}
		})
	}
	for _, cfg := range []inputs{
		{Event: "workflow_dispatch", Bump: "major", Run: "1.1"},
		{Event: "schedule", Run: "01.1"},
		{Event: "pull_request", Run: "1.1"},
	} {
		if _, err := prepareRelease(t.Context(), cfg, time.Now()); err == nil {
			t.Fatalf("accepted %+v", cfg)
		}
	}
}

func samplePlan() plan {
	return plan{
		SHA: strings.Repeat("a", 40), Run: "12.1", Beta: "1.2.3", Changed: true,
		NightlyTag: "nightly-2026-12-30-aaaaaaa-12-1", NightlyVersion: "1.2.3-nightly.20261230.gaaaaaaa.12.1",
	}
}

func passed(p plan) []check {
	return []check{
		{Arch: "amd64", SHA: p.SHA, Run: p.Run, Build: "success", Vet: "success", Test: "success"},
		{Arch: "arm64", SHA: p.SHA, Run: p.Run, Build: "success", Vet: "success", Test: "success"},
	}
}

func TestReleaseGate(t *testing.T) {
	for _, tc := range []struct {
		name, result               string
		changed, requested, forced bool
		want                       string
	}{
		{"new", "success", true, false, false, "beta"},
		{"unchanged", "success", false, false, false, "nightly"},
		{"exact unchanged", "success", false, true, false, "beta"},
		{"failed", "failure", true, false, false, "nightly"},
		{"exact failed", "failure", true, true, false, "nightly"},
		{"forced", "failure", false, true, true, "beta"},
		{"force unchanged", "success", false, false, true, "beta"},
		{"skipped", "skipped", true, false, true, ""},
		{"cancelled", "cancelled", true, true, true, ""},
		{"incomplete", "", true, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := samplePlan()
			p.Changed, p.Requested, p.Force = tc.changed, tc.requested, tc.forced
			reports := passed(p)
			reports[1].Test = tc.result
			r, err := decide(p, reports)
			if tc.want == "" {
				if err == nil {
					t.Fatal("accepted incomplete checks")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tag, version := "v"+p.Beta, p.Beta
			if tc.want == "nightly" {
				tag, version = p.NightlyTag, p.NightlyVersion
			}
			if r.Channel != tc.want || r.Tag != tag || r.Version != version || r.Checks["arm64"].Test != tc.result {
				t.Fatalf("decision %+v", r)
			}
		})
	}
}

func TestRejectUnknownCheckProvenance(t *testing.T) {
	p := samplePlan()
	p.Force = true
	ok := passed(p)
	otherRevision, previousAttempt, unknownPlatform := ok[1], ok[1], ok[1]
	otherRevision.SHA = strings.Repeat("b", 40)
	previousAttempt.Run = "12.0"
	unknownPlatform.Arch = "386"
	for _, tc := range []struct {
		name    string
		reports []check
	}{
		{"missing", ok[:1]}, {"duplicate", []check{ok[0], ok[0]}}, {"extra", append(ok, ok[0])},
		{"different SHA", []check{ok[0], otherRevision}},
		{"old attempt", []check{ok[0], previousAttempt}},
		{"wrong arch", []check{ok[0], unknownPlatform}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decide(p, tc.reports); err == nil {
				t.Fatal("accepted mismatched reports")
			}
		})
	}
}
