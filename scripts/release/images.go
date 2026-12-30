package main

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const image = "ghcr.io/schmayterling/uppies"

type invoke func(context.Context, string, ...string) (string, error)

func manifest(ctx context.Context, run invoke, ref string, body any) (string, error) {
	raw, err := run(ctx, "docker", "buildx", "imagetools", "inspect", "--raw", ref)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(raw), body); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(raw))), nil
}

// Docker's classic store exposes the config digest as the image ID, but
// containerd may expose the index ID. Hash the config referenced by the
// verified single-platform archive without extracting any files.
func imageConfigDigest(filename string) (string, error) {
	f, err := os.Open(filename)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var manifest []struct{ Config string }
	digests := make(map[string]string)
	reader := tar.NewReader(f)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		if header.Name == "manifest.json" {
			if err := json.NewDecoder(reader).Decode(&manifest); err != nil {
				return "", err
			}
			continue
		}
		h := sha256.New()
		if _, err := io.Copy(h, reader); err != nil {
			return "", err
		}
		digests[header.Name] = fmt.Sprintf("sha256:%x", h.Sum(nil))
	}
	if len(manifest) != 1 || digests[manifest[0].Config] == "" {
		return "", errors.New("expected one saved image with its config")
	}
	return digests[manifest[0].Config], nil
}

func pushPlatform(ctx context.Context, run invoke, r release, arch string) (string, error) {
	archive := packagePath(arch, "image.tar")
	config, err := imageConfigDigest(archive)
	if err != nil {
		return "", err
	}
	if _, err := run(ctx, "docker", "load", "--input", archive); err != nil {
		return "", err
	}
	local := "uppies-release:" + arch
	const format = `{{.Os}}/{{.Architecture}} ` +
		`{{index .Config.Labels "org.opencontainers.image.revision"}} ` +
		`{{index .Config.Labels "org.opencontainers.image.version"}}`
	info, err := run(ctx, "docker", "image", "inspect", "--format", format, local)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(info) != "linux/"+arch+" "+r.SHA+" "+r.Version {
		return "", fmt.Errorf("wrong platform, revision or version in %s image", arch)
	}
	remote := image + ":" + r.Tag + "-" + arch
	if _, err := run(ctx, "docker", "tag", local, remote); err != nil {
		return "", err
	}
	if _, err := run(ctx, "docker", "push", "--platform", "linux/"+arch, remote); err != nil {
		return "", err
	}
	var child struct{ Config struct{ Digest string } }
	digest, err := manifest(ctx, run, remote, &child)
	if err != nil {
		return "", err
	}
	if child.Config.Digest != config {
		return "", fmt.Errorf("GHCR returned a different %s image", arch)
	}
	return digest, nil
}

func pushImages(ctx context.Context, run invoke, p publication) (string, error) {
	if !p.complete() {
		return "", nil
	}
	ref := image + ":" + p.Tag
	args := []string{"buildx", "imagetools", "create", "--tag", ref}
	expected := make(map[string]string)
	for _, arch := range architectures {
		digest, err := pushPlatform(ctx, run, p.release, arch)
		if err != nil {
			return "", err
		}
		expected[arch] = digest
		args = append(args, image+"@"+digest)
	}
	if _, err := run(ctx, "docker", args...); err != nil {
		return "", err
	}
	var index struct {
		Manifests []struct {
			Digest   string
			Platform struct{ OS, Architecture string }
		}
	}
	digest, err := manifest(ctx, run, ref, &index)
	if err != nil {
		return "", err
	}
	for _, entry := range index.Manifests {
		arch := entry.Platform.Architecture
		if entry.Platform.OS != "linux" || entry.Digest == "" || entry.Digest != expected[arch] {
			return "", errors.New("unexpected platform or digest in GHCR index")
		}
		delete(expected, arch)
	}
	if len(expected) != 0 {
		return "", errors.New("missing platform in GHCR index")
	}
	return image + "@" + digest, nil
}

func promote(ctx context.Context, run invoke, p publication) error {
	if p.Image == "" {
		return nil
	}
	channels := []string{"nightly"}
	if p.Channel == "beta" {
		// A rerun of an older commit must not roll the beta channel back.
		other, err := run(ctx, "git", "tag", "--no-merged", p.SHA, "--list", "v*")
		if err != nil {
			return err
		}
		advance := true
		for tag := range strings.SplitSeq(other, "\n") {
			if plainVersion.MatchString(strings.TrimPrefix(tag, "v")) {
				advance = false
				break
			}
		}
		if advance {
			channels = append(channels, "beta")
		}
	}
	for _, channel := range channels {
		ref := image + ":" + channel
		if _, err := run(ctx, "docker", "buildx", "imagetools", "create", "--tag", ref, p.Image); err != nil {
			return err
		}
		digest, err := manifest(ctx, run, ref, new(json.RawMessage))
		if err != nil {
			return err
		}
		if image+"@"+digest != p.Image {
			return fmt.Errorf("GHCR %s did not advance to the verified digest", channel)
		}
	}
	return nil
}
