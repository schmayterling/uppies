package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"time"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: release prepare|test-results|decide|record|verify|publish|notify")
		os.Exit(2)
	}
	if err := run(ctx, os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func output(key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = fmt.Printf("%s=%s\n", key, raw)
	return err
}

func verifiedDecision(p plan) (release, error) {
	reports, err := readReports[check]("checks/check-*/*.json")
	if err != nil {
		return release{}, err
	}
	return decide(p, reports)
}

func readPublication(path string) (publication, error) {
	var p publication
	data, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(data, &p)
	return p, err
}

func run(ctx context.Context, step string) error {
	env := os.Getenv
	event := env("GITHUB_EVENT_NAME")
	if env("GITHUB_ACTIONS") != "true" || env("GITHUB_REF") != "refs/heads/main" || env("GITHUB_REPOSITORY") != "schmayterling/uppies" ||
		(event != "schedule" && event != "workflow_dispatch") {
		return errors.New("release commands require a scheduled or dispatched run on Uppies main")
	}
	attempt := env("GITHUB_RUN_NUMBER") + "." + env("GITHUB_RUN_ATTEMPT")
	sha := env("GITHUB_SHA")
	if step == "test-results" {
		return testResults(ctx)
	}
	if step == "prepare" {
		cfg := inputs{Event: event, Bump: env("BUMP"), Version: env("RELEASE_VERSION"), Force: env("FORCE_RELEASE") == "true", Run: attempt}
		p, err := prepareRelease(ctx, cfg, time.Now())
		if err != nil {
			return err
		}
		if p.SHA != sha {
			return errors.New("checkout does not match the triggered revision")
		}
		return output("plan", p)
	}
	if step == "notify" {
		target := env("DISCORD_WEBHOOK_URL")
		if target == "" {
			_, err := fmt.Fprintln(os.Stderr, "::notice::DISCORD_WEBHOOK_URL is unset. Skipping the release announcement.")
			return err
		}
		p, err := readPublication("release/release.json")
		if err != nil {
			return err
		}
		return notify(ctx, target, p, nil)
	}
	var plan plan
	if err := json.Unmarshal([]byte(env("PLAN")), &plan); err != nil {
		return err
	}
	if plan.SHA != sha || plan.Run != attempt || (event == "schedule" && (plan.Force || plan.Requested)) {
		return errors.New("stale or mismatched release plan, rerun all jobs")
	}
	if step == "decide" {
		r, err := verifiedDecision(plan)
		if err != nil {
			return err
		}
		if err := output("release", r); err != nil {
			return err
		}
		_, err = fmt.Printf("channel=%s\ntag=%s\nversion=%s\n", r.Channel, r.Tag, r.Version)
		return err
	}
	var r release
	if err := json.Unmarshal([]byte(env("CHECKED")), &r); err != nil {
		return err
	}
	if r.plan != plan {
		return errors.New("checked release does not match plan")
	}
	switch step {
	case "record":
		b := build{Arch: env("ARCH"), Build: env("BUILD_RESULT"), Package: env("PACKAGE_RESULT"), Verification: env("VERIFY_RESULT")}
		return recordBuild(r, b)
	case "verify":
		decision, err := verifiedDecision(plan)
		if err != nil {
			return err
		}
		if decision.Channel != r.Channel || decision.Tag != r.Tag || decision.Version != r.Version || !maps.Equal(decision.Checks, r.Checks) {
			return errors.New("release decision differs from recorded checks")
		}
		builds, err := readReports[build]("packages/build-*/*.json")
		if err != nil {
			return err
		}
		p, err := classify(decision, builds)
		if err != nil {
			return err
		}
		if err := writeJSON("publication.json", p); err != nil {
			return err
		}
		return output("complete", p.complete())
	case "publish":
		p, err := readPublication("publication.json")
		if err != nil {
			return err
		}
		base, log, err := changelog(ctx, p.Channel, p.SHA)
		if err != nil {
			return err
		}
		published, err := publish(ctx, command, p, base, log, env("GITHUB_RUN_ID"))
		if err != nil {
			return err
		}
		return output("published", published)
	default:
		return errors.New("unknown release command")
	}
}
