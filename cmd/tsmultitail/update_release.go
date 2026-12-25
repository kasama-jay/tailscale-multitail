package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const (
	updateRepo     = "kasama-jay/tailscale-multitail"
	updateAPI      = "https://api.github.com/repos/" + updateRepo + "/releases/latest"
	updateDownload = "https://github.com/" + updateRepo + "/releases/download/"
	updateMaxAsset = 128 << 20
	updateMaxJSON  = 1 << 20
)

type updateRelease struct {
	Tag    string        `json:"tag_name"`
	Assets []updateAsset `json:"assets"`
}

type updateAsset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

func updateHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Port() != "" {
				return errors.New("refusing unsafe release redirect")
			}

			switch req.URL.Hostname() {
			case "api.github.com", "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
				return nil
			default:
				return errors.New("refusing release redirect outside GitHub")
			}
		},
	}
}

func latestUpdateRelease(client *http.Client) (updateRelease, error) {
	resp, err := client.Get(updateAPI)
	if err != nil {
		return updateRelease{}, fmt.Errorf("check latest release: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return updateRelease{}, fmt.Errorf("check latest release: GitHub returned HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, updateMaxJSON+1))
	if err != nil {
		return updateRelease{}, fmt.Errorf("read latest release: %w", err)
	}
	if len(data) > updateMaxJSON {
		return updateRelease{}, errors.New("release metadata is too large")
	}

	var release updateRelease
	if err := json.Unmarshal(data, &release); err != nil {
		return updateRelease{}, fmt.Errorf("decode latest release: %w", err)
	}
	if release.Tag == "" || semver.Canonical(release.Tag) != release.Tag || semver.Prerelease(release.Tag) != "" {
		return updateRelease{}, fmt.Errorf("invalid stable release tag %q", release.Tag)
	}

	return release, nil
}

func (r updateRelease) assetFor(osID, arch string) (updateAsset, error) {
	version := strings.TrimPrefix(r.Tag, "v")
	want := "tailscale-multitail_" + version + "_linux_" + arch + ".tar.gz"
	match := func(name string) bool { return name == want }
	if osID == "arch" {
		archName, ok := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[arch]
		if !ok {
			return updateAsset{}, fmt.Errorf("unsupported Arch Linux architecture %s", arch)
		}

		pattern := regexp.MustCompile(`^tailscale-multitail-` + regexp.QuoteMeta(version) + `-[0-9]+(?:\.[0-9]+)*-` + archName + `\.pkg\.tar\.zst$`)
		match = pattern.MatchString
	}

	var selected updateAsset
	for _, asset := range r.Assets {
		if !match(asset.Name) {
			continue
		}
		if selected.Name != "" {
			return updateAsset{}, fmt.Errorf("release %s has multiple matching packages for %s/%s", r.Tag, osID, arch)
		}

		selected = asset
	}
	if selected.Name == "" {
		return updateAsset{}, fmt.Errorf("release %s has no package for %s/%s", r.Tag, osID, arch)
	}

	return selected, nil
}

func downloadUpdate(client *http.Client, tag string, asset updateAsset, filename string) error {
	digest, ok := strings.CutPrefix(asset.Digest, "sha256:")
	if decoded, err := hex.DecodeString(digest); !ok || err != nil || len(decoded) != sha256.Size {
		return errors.New("GitHub did not provide a valid SHA-256 digest for the release asset")
	}
	if asset.Size <= 0 || asset.Size > updateMaxAsset {
		return errors.New("invalid release asset size")
	}

	resp, err := client.Get(updateDownload + tag + "/" + asset.Name)
	if err != nil {
		return fmt.Errorf("download release asset: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download release asset: GitHub returned HTTP %d", resp.StatusCode)
	}

	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}

	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, asset.Size+1))
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return err
	}
	if n != asset.Size || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), digest) {
		return errors.New("release asset failed size or SHA-256 verification")
	}

	return nil
}

// The release tarball has one top-level directory containing only regular files.
// Do not honor archive ownership, permissions, links, or arbitrary paths.
func extractUpdateArchive(archive, root string) (string, error) {
	file, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer file.Close()

	gz, err := gzip.NewReader(file)
	if err != nil {
		return "", err
	}
	defer gz.Close()

	dir := filepath.Join(filepath.Dir(archive), root)
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", err
	}

	reader := tar.NewReader(io.LimitReader(gz, updateMaxAsset))
	files := make(map[string]bool)
	for {
		hdr, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if hdr.Typeflag == tar.TypeDir && strings.TrimSuffix(hdr.Name, "/") == root {
			continue
		}

		name, ok := strings.CutPrefix(hdr.Name, root+"/")
		if !ok || !filepath.IsLocal(name) || name == "." || name != filepath.Base(name) || hdr.Typeflag != tar.TypeReg {
			return "", fmt.Errorf("unexpected archive entry %q", hdr.Name)
		}

		var mode os.FileMode = 0600
		if name == "install.sh" {
			mode = 0700
		}

		out, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return "", err
		}

		_, copyErr := io.Copy(out, reader)
		if err := errors.Join(copyErr, out.Close()); err != nil {
			return "", err
		}

		files[name] = true
	}

	for _, name := range []string{"install.sh", "SHA256SUMS", "tailscale-multitaild", "tsmultitail", updateUnit} {
		if !files[name] {
			return "", fmt.Errorf("release archive is missing %s", name)
		}
	}

	return dir, nil
}
