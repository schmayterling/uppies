// Command release prepares and publishes the checked Uppies release from Actions.
package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var (
	plainVersion  = regexp.MustCompile("^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$")
	runNumber     = regexp.MustCompile("^[1-9][0-9]*\\.[1-9][0-9]*$")
	nightlyTag    = regexp.MustCompile("^nightly-(broken-)?[0-9]{4}-[0-9]{2}-[0-9]{2}-[0-9a-f]{7}(-[0-9]+-[0-9]+)?$")
	architectures = [...]string{"amd64", "arm64"}
)

type inputs struct {
	Event, Bump, Version, Run string
	Force                     bool
}

type plan struct {
	SHA            string `json:"sha"`
	Run            string `json:"run"`
	Beta           string `json:"betaVersion"`
	NightlyTag     string `json:"nightlyTag"`
	NightlyVersion string `json:"nightlyVersion"`
	Changed        bool   `json:"changed"`
	Requested      bool   `json:"requested"`
	Force          bool   `json:"forceRelease"`
}

type check struct {
	Arch  string `json:"arch"`
	SHA   string `json:"sha"`
	Run   string `json:"run"`
	Build string `json:"build"`
	Vet   string `json:"vet"`
	Test  string `json:"test"`
}

type release struct {
	plan
	Channel string           `json:"channel"`
	Tag     string           `json:"tag"`
	Version string           `json:"version"`
	Checks  map[string]check `json:"checks"`
}

func command(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	if name == "git" {
		return strings.TrimSpace(string(out)), nil
	}
	return string(out), nil
}

// Canonical decimal components compare by length first, even beyond uint64.
func newer(a, b string) bool {
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	for i, part := range left {
		if len(part) != len(right[i]) {
			return len(part) > len(right[i])
		}
		if part != right[i] {
			return part > right[i]
		}
	}
	return false
}

func nextVersion(latest, bump string) string {
	// Uppies started at v1.0.0 and has no package version in go.mod.
	const floor = "1.0.0"
	if latest == "" {
		return floor
	}
	parts := strings.Split(latest, ".")
	index := 2
	if bump == "minor" {
		index = 1
		parts[2] = "0"
	}
	n, _ := new(big.Int).SetString(parts[index], 10)
	parts[index] = n.Add(n, big.NewInt(1)).String()
	next := strings.Join(parts, ".")
	if newer(floor, next) {
		return floor
	}
	return next
}

func prepareRelease(ctx context.Context, cfg inputs, now time.Time) (plan, error) {
	switch cfg.Event {
	case "schedule":
		cfg.Bump, cfg.Version, cfg.Force = "patch", "", false
	case "workflow_dispatch":
		if cfg.Bump == "" {
			cfg.Bump = "patch"
		}
	default:
		return plan{}, errors.New("expected schedule or workflow_dispatch")
	}
	if cfg.Bump != "patch" && cfg.Bump != "minor" {
		return plan{}, errors.New("expected patch or minor")
	}
	if !runNumber.MatchString(cfg.Run) {
		return plan{}, errors.New("invalid run identity")
	}
	requested, caret := strings.CutSuffix(cfg.Version, "^")
	if cfg.Version != "" && !plainVersion.MatchString(requested) {
		return plan{}, errors.New("version must be plain semver with an optional trailing ^")
	}
	sha, err := command(ctx, "git", "rev-parse", "HEAD")
	if err != nil {
		return plan{}, err
	}
	tags, err := command(ctx, "git", "tag", "--list", "v*")
	if err != nil {
		return plan{}, err
	}
	latest := ""
	for tag := range strings.SplitSeq(tags, "\n") {
		v := strings.TrimPrefix(tag, "v")
		if !plainVersion.MatchString(v) {
			continue
		}
		if v == requested {
			return plan{}, errors.New("requested version tag already exists")
		}
		if latest == "" || newer(v, latest) {
			latest = v
		}
	}
	beta := nextVersion(latest, cfg.Bump)
	if requested != "" {
		beta = requested
	}
	changed := true
	if latest != "" {
		count, err := command(ctx, "git", "rev-list", "--count", "refs/tags/v"+latest+"..HEAD")
		if err != nil {
			return plan{}, err
		}
		changed = count != "0"
	}
	day := now.UTC().Format(time.DateOnly)
	tag := "nightly-" + day + "-" + sha[:7] + "-" + strings.ReplaceAll(cfg.Run, ".", "-")
	// Leave room for the -amd64 and -arm64 tags within Docker's 128 byte limit.
	if len(beta)+len("v-amd64") > 128 || len(tag)+len("-amd64") > 128 {
		return plan{}, errors.New("version or run identity is too long for a container tag")
	}
	return plan{
		SHA: sha, Run: cfg.Run, Beta: beta, Force: cfg.Force || caret, Requested: requested != "", Changed: changed,
		NightlyTag: tag, NightlyVersion: beta + "-nightly." + strings.ReplaceAll(day, "-", "") + ".g" + sha[:7] + "." + cfg.Run,
	}, nil
}

func decide(p plan, reports []check) (release, error) {
	checks := make(map[string]check)
	passed := true
	for _, report := range reports {
		if report.SHA != p.SHA || report.Run != p.Run || (report.Arch != "amd64" && report.Arch != "arm64") {
			return release{}, errors.New("check report has an unexpected revision, attempt or platform")
		}
		if _, exists := checks[report.Arch]; exists {
			return release{}, errors.New("duplicate check report")
		}
		checks[report.Arch] = report
		for _, result := range []string{report.Build, report.Vet, report.Test} {
			switch result {
			case "success":
			case "failure":
				passed = false
			default:
				return release{}, fmt.Errorf("incomplete checks for %s", report.Arch)
			}
		}
	}
	if len(checks) != len(architectures) {
		return release{}, errors.New("missing check report")
	}
	r := release{plan: p, Checks: checks, Channel: "nightly", Tag: p.NightlyTag, Version: p.NightlyVersion}
	if p.Force || (passed && (p.Changed || p.Requested)) {
		r.Channel, r.Tag, r.Version = "beta", "v"+p.Beta, p.Beta
	}
	return r, nil
}

func changelog(ctx context.Context, channel, sha string) (string, string, error) {
	tags, err := command(ctx, "git", "tag", "--merged", sha)
	if err != nil {
		return "", "", err
	}
	args := []string{"describe", "--tags", "--abbrev=0"}
	for tag := range strings.SplitSeq(tags, "\n") {
		v, versioned := strings.CutPrefix(tag, "v")
		if (versioned && plainVersion.MatchString(v)) || (channel == "nightly" && nightlyTag.MatchString(tag)) {
			args = append(args, "--match", tag)
		}
	}
	base, rev := "", sha
	if len(args) > 3 {
		base, err = command(ctx, "git", append(args, sha)...)
		if err != nil {
			return "", "", err
		}
		rev = "refs/tags/" + base + ".." + sha
	}
	log, err := command(ctx, "git", "log", "--format=%H%x09%s", rev)
	return base, log, err
}
