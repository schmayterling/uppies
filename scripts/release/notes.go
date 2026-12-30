package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const projectURL = "https://github.com/schmayterling/uppies"

func (p publication) downloads() string {
	var links []string
	for _, arch := range architectures {
		name := p.archive(arch)
		if _, ok := p.Assets[name]; ok {
			links = append(links, fmt.Sprintf("[%s](%s/releases/download/%s/%s)", name, projectURL, p.Tag, name))
		}
	}
	if len(links) == 0 {
		return "No verified binaries are available for this release."
	}
	return strings.Join(links, "\n\n")
}

func (p publication) notice() string {
	if p.Force {
		return "A maintainer forced this release. Review the recorded check results before installing."
	}
	if p.Channel == "nightly" {
		return "Nightlies may break. Back up your database before upgrading."
	}
	return "Both Linux platforms passed all required checks."
}

func (p publication) notes(base, log, runID string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Uppies %s from [%s](%s/commit/%s). %s\n\n", p.Channel, p.SHA[:7], projectURL, p.SHA, p.notice())
	for _, arch := range architectures {
		c := p.Checks[arch]
		fmt.Fprintf(&out, "- Linux %s checks: build %s, vet %s, race tests %s. ", arch, c.Build, c.Vet, c.Test)
		b, ok := p.Reports[arch]
		if !ok {
			out.WriteString("Package report missing.\n")
			continue
		}
		fmt.Fprintf(&out, "Release build %s, package %s, verification %s.\n", b.Build, b.Package, b.Verification)
	}
	fmt.Fprintf(&out, "\n[Build and test logs](%s/actions/runs/%s)\n\n%s\n", projectURL, runID, p.downloads())
	if p.Image != "" {
		fmt.Fprintf(&out, "\nContainer `%s:%s` (linux/amd64 and linux/arm64)\n\n`%s`\n", image, p.Tag, p.Image)
	} else {
		out.WriteString("\nThe container channels remain unchanged because this release lacks a verified platform.\n")
	}
	for _, arch := range architectures {
		name := p.archive(arch)
		if sum, ok := p.Assets[name]; ok {
			fmt.Fprintf(&out, "\nSHA256 (`%s`) `%s`\n", name, sum)
		}
	}
	out.WriteString("\n## Changes\n\n")
	escape := strings.NewReplacer(
		"\\", "\\\\", "`", "\\`", "*", "\\*", "_", "\\_",
		"[", "\\[", "]", "\\]", "<", "\\<", ">", "\\>", "@", "&#64;",
	)
	for line := range strings.SplitSeq(log, "\n") {
		sha, title, ok := strings.Cut(line, "\t")
		if !ok || len(sha) != 40 {
			continue
		}
		// Subjects are contributor text, including Markdown and possible mentions.
		title = escape.Replace(title)
		entry := fmt.Sprintf("- %s ([%s](%s/commit/%s))\n", title, sha[:7], projectURL, sha)
		if out.Len()+len(entry) > 100000 {
			out.WriteString("Additional changes are available in the repository history.\n")
			break
		}
		out.WriteString(entry)
	}
	if log == "" {
		out.WriteString("No new commits.\n")
	}
	if base != "" {
		end := p.SHA
		if p.Channel == "beta" {
			end = p.Tag
		}
		fmt.Fprintf(&out, "\n[Full comparison](%s/compare/%s...%s)\n", projectURL, base, end)
	}
	return out.String()
}

func (p publication) announcement() map[string]any {
	color := 9807270
	if p.Channel == "beta" {
		color = 9568176
	}
	return map[string]any{
		"content":          fmt.Sprintf("New Uppies %s released: **%s**", p.Channel, p.Tag),
		"allowed_mentions": map[string]any{"parse": []string{}},
		"embeds": []map[string]any{{
			"title":       "Uppies " + p.Version,
			"url":         projectURL + "/releases/tag/" + p.Tag,
			"description": fmt.Sprintf("Built from [%s](%s/commit/%s).\n\n%s", p.SHA[:7], projectURL, p.SHA, p.downloads()),
			"color":       color,
			"footer":      map[string]string{"text": p.notice()},
		}},
	}
}

func notify(ctx context.Context, target string, p publication, transport http.RoundTripper) error {
	if target == "" {
		return nil
	}
	// Request and transport errors may include the entire credential.
	failed := errors.New("Discord announcement failed")
	endpoint, err := url.Parse(target)
	if err != nil || endpoint.Scheme != "https" || endpoint.User != nil {
		return failed
	}
	if endpoint.Host != "discord.com" && endpoint.Host != "discordapp.com" {
		return failed
	}
	query := endpoint.Query()
	query.Set("wait", "true")
	endpoint.RawQuery = query.Encode()
	payload, err := json.Marshal(p.announcement())
	if err != nil {
		return failed
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(payload))
	if err != nil {
		return failed
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{
		Timeout: 30 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return failed
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%w (HTTP %d)", failed, resp.StatusCode)
	}
	return nil
}
