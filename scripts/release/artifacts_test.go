package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checked(t *testing.T, p plan) release {
	t.Helper()
	r, err := decide(p, passed(p))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func makeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// Docker's classic and containerd stores put the config in different
// locations. In both formats the manifest points to its exact bytes.
func savedImage(t *testing.T, arch string) string {
	t.Helper()
	name := strings.TrimPrefix(digest(arch), "sha256:")
	config := name + ".json"
	if arch == "arm64" {
		config = "blobs/sha256/" + name
	}
	var data bytes.Buffer
	w := tar.NewWriter(&data)
	for _, file := range []struct{ path, contents string }{
		{config, arch},
		{"manifest.json", fmt.Sprintf(`[{"Config":%q}]`, config)},
	} {
		h := tar.Header{Name: file.path, Mode: 0644, Size: int64(len(file.contents))}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(file.contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return data.String()
}

func verified(t *testing.T, r release, arch string) build {
	t.Helper()
	archive, imageTar := "archive for "+arch, savedImage(t, arch)
	makeFile(t, packagePath(arch, r.archive(arch)), archive)
	makeFile(t, packagePath(arch, "image.tar"), imageTar)
	return build{
		Arch: arch, SHA: r.SHA, Run: r.Run, Tag: r.Tag, Channel: r.Channel, Version: r.Version,
		Build: "success", Package: "success", Verification: "success",
		ArchiveHash: fmt.Sprintf("%x", sha256.Sum256([]byte(archive))), ImageHash: fmt.Sprintf("%x", sha256.Sum256([]byte(imageTar))),
	}
}

func TestMetadataOnlyChecksum(t *testing.T) {
	t.Chdir(t.TempDir())
	p, err := classify(checked(t, samplePlan()), nil)
	if err != nil {
		t.Fatal(err)
	}
	files, err := p.attachments()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || p.complete() {
		t.Fatalf("unexpected metadata-only release: %v", files)
	}
	sum, err := checksum("release/release.json")
	if err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile("release/SHA256SUMS.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(sums) != sum+"  release.json\n" {
		t.Fatalf("metadata checksum mismatch: %s", sums)
	}
}

func TestSingleDownloadedArtifact(t *testing.T) {
	t.Chdir(t.TempDir())
	r := checked(t, samplePlan())
	makeFile(t, r.archive("arm64"), "verified archive")
	makeFile(t, "image.tar", "verified image")
	b := build{Arch: "arm64", Build: "success", Package: "success", Verification: "success"}
	if err := recordBuild(r, b); err != nil {
		t.Fatal(err)
	}
	// download-artifact v8 extracts a single match directly into its destination.
	if err := os.Rename("dist", "packages"); err != nil {
		t.Fatal(err)
	}
	reports, err := readReports[build]("packages/build-*/*.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := classify(r, reports)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Assets) != 1 || p.Assets[r.archive("arm64")] == "" || p.complete() {
		t.Fatalf("expected only the verified arm64 download, got %v", p.Assets)
	}
	if !strings.Contains(p.notes("", "", "123"), "Package report missing") {
		t.Fatal("missing platform not reported")
	}
}

func TestPackageProvenance(t *testing.T) {
	t.Chdir(t.TempDir())
	r := checked(t, samplePlan())
	a, b := verified(t, r, "amd64"), verified(t, r, "arm64")
	pub, err := classify(r, []build{a, b})
	if err != nil || !pub.complete() {
		t.Fatalf("complete: %+v %v", pub, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*build)
	}{
		{"duplicate", func(b *build) { b.Arch = "amd64" }},
		{"unknown", func(b *build) { b.Arch = "mips" }},
		{"revision", func(b *build) { b.SHA = strings.Repeat("c", 40) }},
		{"attempt", func(b *build) { b.Run = "12.0" }},
		{"channel", func(b *build) { b.Channel = "nightly" }},
		{"tag", func(b *build) { b.Tag = "v1.2.4" }},
		{"version", func(b *build) { b.Version = "1.2.4" }},
		{"archive", func(b *build) { b.ArchiveHash = "" }},
		{"image", func(b *build) { b.ImageHash = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := b
			tc.change(&changed)
			if _, err := classify(r, []build{a, changed}); err == nil {
				t.Fatal("accepted wrong report")
			}
		})
	}
	makeFile(t, packagePath("arm64", r.archive("arm64")), "")
	if _, err := classify(r, []build{a, b}); err == nil {
		t.Fatal("accepted an empty archive")
	}
}

func TestExcludeUnverifiedDownloads(t *testing.T) {
	t.Chdir(t.TempDir())
	r := checked(t, samplePlan())
	a, b := verified(t, r, "amd64"), verified(t, r, "arm64")
	b.Verification = "failure"
	makeFile(t, packagePath("amd64", "unrelated.tar.gz"), "unrelated")
	pub, err := classify(r, []build{a, b})
	if err != nil {
		t.Fatal(err)
	}
	files, err := pub.attachments()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 || filepath.Base(files[2]) != r.archive("amd64") {
		t.Fatalf("unexpected attachments: %s", files)
	}
	sums, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(sums) != a.ArchiveHash+"  "+r.archive("amd64")+"\n" {
		t.Fatalf("unexpected sums: %s", sums)
	}
	subject := strings.Repeat("b", 40) + "\tFix [alerts] *today* @everyone"
	notes := pub.notes("v1.2.2", subject, "42")
	for _, fragment := range []string{"verification failure", "[Build and test logs]", "/actions/runs/42", "/compare/v1.2.2...v1.2.3",
		"Fix \\[alerts\\] \\*today\\*", a.ArchiveHash, "/releases/download/v1.2.3/" + r.archive("amd64")} {
		if !strings.Contains(notes, fragment) {
			t.Errorf("notes missing %q", fragment)
		}
	}
	payload, err := json.Marshal(pub.announcement())
	if err != nil {
		t.Fatal(err)
	}
	combined := notes + string(payload)
	if strings.Contains(combined, r.archive("arm64")) || strings.Contains(combined, "unrelated") || strings.Contains(combined, "@everyone") {
		t.Fatal("unverified download or unsafe mention appeared")
	}
	r.Force = true
	if _, err := classify(r, []build{a, b}); err == nil {
		t.Fatal("force bypassed failed verification")
	}
	if _, err := classify(r, nil); err == nil {
		t.Fatal("force bypassed missing build reports")
	}
}

func TestDecisionRecheckedBeforePublication(t *testing.T) {
	t.Chdir(t.TempDir())
	p := samplePlan()
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_EVENT_NAME", "schedule")
	t.Setenv("GITHUB_REF", "refs/heads/main")
	t.Setenv("GITHUB_REPOSITORY", "schmayterling/uppies")
	t.Setenv("GITHUB_SHA", p.SHA)
	t.Setenv("GITHUB_RUN_NUMBER", "12")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	cfg, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := json.Marshal(checked(t, p))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLAN", string(cfg))
	t.Setenv("CHECKED", string(decision))
	reports := passed(p)
	for _, report := range reports {
		file := "checks/check-" + report.Arch + "/check.json"
		makeFile(t, file, "")
		if err := writeJSON(file, report); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(t.Context(), "verify"); err != nil {
		t.Fatal(err)
	}
	pub, err := readPublication("publication.json")
	if err != nil || len(pub.Assets) != 0 || pub.Channel != "beta" {
		t.Fatalf("metadata only: %v %+v", err, pub)
	}
	reports[0].Vet = "failure"
	if err := writeJSON("checks/check-amd64/check.json", reports[0]); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), "verify"); err == nil {
		t.Fatal("accepted changed check reports")
	}
	t.Setenv("GITHUB_REF", "refs/heads/feature")
	if err := run(t.Context(), "decide"); err == nil {
		t.Fatal("accepted branch dispatch")
	}
}
