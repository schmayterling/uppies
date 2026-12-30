package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type build struct {
	Arch         string `json:"arch"`
	SHA          string `json:"sha"`
	Run          string `json:"run"`
	Channel      string `json:"channel"`
	Tag          string `json:"tag"`
	Version      string `json:"version"`
	Build        string `json:"build"`
	Package      string `json:"package"`
	Verification string `json:"verification"`
	ArchiveHash  string `json:"archiveSHA256,omitempty"`
	ImageHash    string `json:"imageSHA256,omitempty"`
}

func (b build) verified() bool {
	return b.Build == "success" && b.Package == "success" && b.Verification == "success"
}

func (r release) archive(arch string) string {
	return "uppies-" + r.Version + "-linux-" + arch + ".tar.gz"
}

func readReports[T any](pattern string) ([]T, error) {
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	var reports []T
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var report T
		if err := json.Unmarshal(data, &report); err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		reports = append(reports, report)
	}
	return reports, nil
}

func writeJSON(filename string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filename, append(data, '\n'), 0644)
}

func checksum(name string) (string, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", errors.New("expected a non-empty regular file")
	}
	file, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func recordBuild(r release, b build) error {
	if _, ok := r.Checks[b.Arch]; !ok {
		return errors.New("unknown build architecture")
	}
	b.SHA, b.Run, b.Channel, b.Tag, b.Version = r.SHA, r.Run, r.Channel, r.Tag, r.Version
	if err := os.Mkdir("dist", 0755); err != nil {
		return err
	}
	dir := filepath.Join("dist", "build-"+b.Arch)
	if err := os.Mkdir(dir, 0755); err != nil {
		return err
	}
	if b.verified() {
		var err error
		archive := r.archive(b.Arch)
		b.ArchiveHash, err = checksum(archive)
		if err != nil {
			return err
		}
		b.ImageHash, err = checksum("image.tar")
		if err != nil {
			return err
		}
		for _, name := range []string{archive, "image.tar"} {
			if err := os.Rename(name, filepath.Join(dir, name)); err != nil {
				return err
			}
		}
	}
	return writeJSON(filepath.Join(dir, "report.json"), b)
}

type publication struct {
	release
	Reports map[string]build  `json:"reports"`
	Assets  map[string]string `json:"sha256"`
	Image   string            `json:"image,omitempty"`
}

func packagePath(arch, name string) string {
	return filepath.Join("packages", "build-"+arch, name)
}

func classify(r release, builds []build) (publication, error) {
	pub := publication{release: r, Reports: make(map[string]build), Assets: make(map[string]string)}
	for _, b := range builds {
		_, expected := r.Checks[b.Arch]
		_, duplicate := pub.Reports[b.Arch]
		if !expected || duplicate || b.SHA != r.SHA || b.Run != r.Run || b.Tag != r.Tag || b.Version != r.Version || b.Channel != r.Channel {
			return publication{}, errors.New("build report does not match the checked decision or repeats a platform")
		}
		pub.Reports[b.Arch] = b
		if !b.verified() {
			continue
		}
		archive := r.archive(b.Arch)
		for name, expectedHash := range map[string]string{archive: b.ArchiveHash, "image.tar": b.ImageHash} {
			got, err := checksum(packagePath(b.Arch, name))
			if err != nil {
				return publication{}, err
			}
			if got != expectedHash {
				return publication{}, fmt.Errorf("checksum mismatch for %s on %s", name, b.Arch)
			}
		}
		pub.Assets[archive] = b.ArchiveHash
	}
	if r.Force && !pub.complete() {
		return publication{}, errors.New("force cannot override a package or verification failure")
	}
	return pub, nil
}

func (p publication) complete() bool {
	return len(p.Assets) == len(architectures)
}

func (p publication) attachments() ([]string, error) {
	if err := os.Mkdir("release", 0755); err != nil {
		return nil, err
	}
	var sums strings.Builder
	files := []string{"release/SHA256SUMS.txt", "release/release.json"}
	for _, arch := range architectures {
		name := p.archive(arch)
		if sum, ok := p.Assets[name]; ok {
			fmt.Fprintf(&sums, "%s  %s\n", sum, name)
			files = append(files, packagePath(arch, name))
		}
	}
	if err := writeJSON(files[1], p); err != nil {
		return nil, err
	}
	if sums.Len() == 0 {
		sum, err := checksum(files[1])
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&sums, "%s  release.json\n", sum)
	}
	if err := os.WriteFile(files[0], []byte(sums.String()), 0644); err != nil {
		return nil, err
	}
	return files, nil
}
