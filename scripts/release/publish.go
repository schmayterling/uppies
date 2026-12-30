package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type remoteRelease struct {
	IsDraft         bool
	TargetCommitish string
	Assets          []struct{ Name, Digest string }
}

// Query drafts as well as published releases. A failed lookup must not trigger creation.
func openDraft(ctx context.Context, run invoke, r release) (bool, error) {
	filter := fmt.Sprintf(`.[] | select(.tag_name == %q) | {isDraft:.draft,targetCommitish:.target_commitish}`, r.Tag)
	raw, err := run(ctx, "gh", "api", "--paginate", "repos/{owner}/{repo}/releases?per_page=100", "--jq", filter)
	if err != nil {
		return false, err
	}
	exists := strings.TrimSpace(raw) != ""
	if exists {
		var found remoteRelease
		if err := json.Unmarshal([]byte(raw), &found); err != nil {
			return false, err
		}
		if !found.IsDraft {
			return false, nil
		}
		if found.TargetCommitish != r.SHA {
			return false, errors.New("draft targets a different commit")
		}
	}
	tags, err := run(ctx, "git", "tag", "--list", r.Tag)
	if err != nil {
		return false, err
	}
	if tags != "" {
		return false, errors.New("release tag already exists")
	}
	if !exists {
		title := fmt.Sprintf("Uppies %s (%s)", r.Version, r.Channel)
		_, err := run(ctx, "gh", "release", "create", r.Tag, "--target", r.SHA,
			"--title", title, "--draft", "--notes", "Preparing verified assets.")
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

func draftAssets(ctx context.Context, run invoke, r release) (map[string]string, error) {
	raw, err := run(ctx, "gh", "release", "view", r.Tag, "--json", "isDraft,targetCommitish,assets")
	if err != nil {
		return nil, err
	}
	var draft remoteRelease
	if err := json.Unmarshal([]byte(raw), &draft); err != nil {
		return nil, err
	}
	if !draft.IsDraft || draft.TargetCommitish != r.SHA {
		return nil, errors.New("expected a matching draft release")
	}
	hashes := make(map[string]string)
	for _, a := range draft.Assets {
		if _, ok := hashes[a.Name]; ok {
			return nil, errors.New("duplicate release asset")
		}
		hashes[a.Name] = a.Digest
	}
	return hashes, nil
}

func upload(ctx context.Context, run invoke, p publication, files []string) error {
	expected := make(map[string]string)
	for _, path := range files {
		name := filepath.Base(path)
		hash, ok := p.Assets[name]
		if !ok {
			metadata, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			hash = fmt.Sprintf("%x", sha256.Sum256(metadata))
		}
		expected[name] = "sha256:" + hash
	}
	assets, err := draftAssets(ctx, run, p.release)
	if err != nil {
		return err
	}
	for name := range assets {
		if _, ok := expected[name]; !ok {
			if _, err := run(ctx, "gh", "release", "delete-asset", p.Tag, "--yes", "--", name); err != nil {
				return err
			}
		}
	}
	args := []string{"release", "upload", p.Tag, "--clobber"}
	if _, err := run(ctx, "gh", append(args, files...)...); err != nil {
		return err
	}
	uploaded, err := draftAssets(ctx, run, p.release)
	if err != nil {
		return err
	}
	if len(uploaded) != len(expected) {
		return errors.New("unexpected draft asset count")
	}
	for name, want := range expected {
		if uploaded[name] != want {
			return fmt.Errorf("GitHub asset checksum mismatch for %s", name)
		}
	}
	return nil
}

func publish(ctx context.Context, run invoke, p publication, base, log, runID string) (bool, error) {
	active, err := openDraft(ctx, run, p.release)
	if err != nil || !active {
		return false, err
	}
	p.Image, err = pushImages(ctx, run, p)
	if err != nil {
		return false, err
	}
	files, err := p.attachments()
	if err != nil {
		return false, err
	}
	notes := p.notes(base, log, runID)
	if err := os.WriteFile("release-notes.md", []byte(notes), 0644); err != nil {
		return false, err
	}
	if err := upload(ctx, run, p, files); err != nil {
		return false, err
	}
	beta := p.Channel == "beta"
	_, err = run(ctx, "gh", "release", "edit", p.Tag, "--notes-file", "release-notes.md", "--draft=false",
		"--prerelease="+strconv.FormatBool(!beta), "--latest="+strconv.FormatBool(beta && len(p.Assets) > 0))
	if err != nil {
		return false, err
	}
	if err := promote(ctx, run, p); err != nil {
		return false, err
	}
	return true, nil
}
