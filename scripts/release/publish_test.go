package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func digest(raw string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(raw))) }

func TestDraftRecoveryAndImmutableRerun(t *testing.T) {
	r := checked(t, samplePlan())
	uploads := 0
	draft, published := false, false
	assets := map[string]string{"stale.tar.gz": "stale"}
	fake := func(_ context.Context, bin string, args ...string) (string, error) {
		t.Helper()
		if bin == "gh" && args[0] == "api" {
			if !draft && !published {
				return "", nil
			}
			return fmt.Sprintf(`{"isDraft":%t,"targetCommitish":"%s"}`, draft, r.SHA), nil
		}
		if published {
			t.Fatal("already published release was touched")
		}
		if bin == "git" && args[0] == "tag" {
			return "", nil
		}
		if bin != "gh" {
			t.Fatalf("unexpected command on partial release: %s", bin)
		}
		switch args[1] {
		case "create":
			if draft || !slices.Contains(args, "--draft") || !slices.Contains(args, r.SHA) {
				t.Fatal("draft creation or target mismatch")
			}
			draft = true
		case "view":
			var entries []map[string]string
			for name, hash := range assets {
				entries = append(entries, map[string]string{"name": name, "digest": hash})
			}
			response, err := json.Marshal(map[string]any{"isDraft": draft, "targetCommitish": r.SHA, "assets": entries})
			return string(response), err
		case "delete-asset":
			delete(assets, args[len(args)-1])
		case "upload":
			uploads++
			if uploads == 1 {
				return "", errors.New("interrupted")
			}
			for _, name := range args[4:] {
				raw, err := os.ReadFile(name)
				if err != nil {
					return "", err
				}
				assets[filepath.Base(name)] = digest(string(raw))
			}
			if uploads == 2 {
				assets["release.json"] = "corrupt"
			}
		case "edit":
			if !slices.Contains(args, "--latest=true") || !slices.Contains(args, "--prerelease=false") || !slices.Contains(args, "--draft=false") {
				t.Fatal("incorrect beta publication flags")
			}
			draft, published = false, true
		default:
			t.Fatalf("unexpected command: %s %v", bin, args)
		}
		return "", nil
	}
	attempt := func() (bool, error) {
		t.Helper()
		t.Chdir(t.TempDir())
		pub, err := classify(r, []build{verified(t, r, "amd64")})
		if err != nil {
			t.Fatal(err)
		}
		return publish(t.Context(), fake, pub, "v1.2.2", "", "123")
	}
	if announce, err := attempt(); err == nil || announce || !draft {
		t.Fatal("interrupted upload did not leave a retryable draft")
	}
	if announce, err := attempt(); err == nil || announce || !draft {
		t.Fatal("digest mismatch did not stop publication")
	}
	if announce, err := attempt(); err != nil || !announce || !published {
		t.Fatalf("draft retry: %v", err)
	}
	if len(assets) != 3 || assets["stale.tar.gz"] != "" || assets[r.archive("amd64")] == "" || assets["SHA256SUMS.txt"] == "" {
		t.Fatalf("unexpected attachments after retry %v", assets)
	}
	if announce, err := attempt(); err != nil || announce {
		t.Fatal("published release was announced twice")
	}
}

func TestDraftLookupFailsClosed(t *testing.T) {
	r := checked(t, samplePlan())
	for _, tc := range []struct {
		name, response string
		err            error
	}{
		{"wrong revision", `{"isDraft":true,"targetCommitish":"different"}`, nil},
		{"no access", "", errors.New("unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := func(_ context.Context, bin string, args ...string) (string, error) {
				if bin != "gh" || args[0] != "api" {
					t.Fatal("unexpected write or further action")
				}
				return tc.response, tc.err
			}
			if ok, err := openDraft(t.Context(), fake, r); err == nil || ok {
				t.Fatal("draft lookup failed open")
			}
		})
	}
}

func TestVerifyImageIdentity(t *testing.T) {
	t.Chdir(t.TempDir())
	r := checked(t, samplePlan())
	pub, err := classify(r, []build{verified(t, r, "amd64"), verified(t, r, "arm64")})
	if err != nil {
		t.Fatal(err)
	}
	amd := fmt.Sprintf(`{"config":{"digest":"%s"}}`, digest("amd64"))
	arm := fmt.Sprintf(`{"config":{"digest":"%s"}}`, digest("arm64"))
	descriptor := func(arch, hash string) string {
		return fmt.Sprintf(`{"platform":{"os":"linux","architecture":"%s"},"digest":"%s"}`, arch, hash)
	}
	a, b := descriptor("amd64", digest(amd)), descriptor("arm64", digest(arm))
	for _, tc := range []struct {
		name, revision, child, entries string
		valid                          bool
	}{
		{"complete", r.SHA, arm, a + "," + b, true},
		{"wrong revision", "old", arm, a + "," + b, false},
		{"replaced child", r.SHA, amd, a + "," + b, false},
		{"missing arm64", r.SHA, arm, a, false},
		{"duplicate architecture", r.SHA, arm, a + "," + a, false},
		{"swapped image", r.SHA, arm, a + "," + descriptor("arm64", digest(amd)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := `{"manifests":[` + tc.entries + `]}`
			fake := func(_ context.Context, bin string, args ...string) (string, error) {
				if bin != "docker" {
					t.Fatalf("unexpected command %s", bin)
				}
				last := args[len(args)-1]
				switch args[0] {
				case "load", "tag", "push":
					return "", nil
				case "image":
					arch := strings.TrimPrefix(last, "uppies-release:")
					info := "linux/" + arch + " " + tc.revision + " " + r.Version
					if strings.Contains(args[3], "{{.Id}}") {
						// Containerd reports an index ID even for a single platform.
						id := digest(arch)
						if arch == "arm64" {
							id = digest("containerd index")
						}
						return id + " " + info, nil
					}
					return info, nil
				case "buildx":
					if args[2] == "create" {
						if !slices.Contains(args, image+"@"+digest(amd)) || !slices.Contains(args, image+"@"+digest(arm)) {
							t.Fatal("manifest did not pin both platform digests")
						}
						return "", nil
					}
					switch last {
					case image + ":" + r.Tag + "-amd64":
						return amd, nil
					case image + ":" + r.Tag + "-arm64":
						return tc.child, nil
					case image + ":" + r.Tag:
						return index, nil
					}
				}
				t.Fatalf("unexpected command %v", args)
				return "", nil
			}
			got, err := pushImages(t.Context(), fake, pub)
			if tc.valid {
				if err != nil || got != image+"@"+digest(index) {
					t.Fatalf("index %q: %v", got, err)
				}
				return
			}
			if err == nil || got != "" {
				t.Fatal("unverified image returned for promotion")
			}
		})
	}
}

func TestRollingImageChannels(t *testing.T) {
	const index = `{"manifests":[]}`
	for _, tc := range []struct {
		name, channel, other string
		channels             []string
	}{
		{"beta", "beta", "", []string{image + ":nightly", image + ":beta"}},
		{"nightly", "nightly", "", []string{image + ":nightly"}},
		{"newer beta", "beta", "v1.3.0", []string{image + ":nightly"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var channels []string
			fake := func(_ context.Context, bin string, args ...string) (string, error) {
				if bin == "git" {
					return tc.other, nil
				}
				if args[2] == "create" {
					channels = append(channels, args[4])
				}
				return index, nil
			}
			p := publication{Channel: tc.channel, Image: image + "@" + digest(index)}
			if err := promote(t.Context(), fake, p); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(channels, tc.channels) {
				t.Fatalf("promoted %v, expected %v", channels, tc.channels)
			}
		})
	}
}
