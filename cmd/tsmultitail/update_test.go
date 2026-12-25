package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type updateTransport func(*http.Request) (*http.Response, error)

func (f updateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestUpdate(t *testing.T) {
	const tag = "v1.9.1"
	const archAsset = "tailscale-multitail-1.9.1-2-x86_64.pkg.tar.zst"
	const linuxRoot = "tailscale-multitail_1.9.1_linux_amd64"
	const linuxAsset = linuxRoot + ".tar.gz"
	linuxPayload := updateTestArchive(t, linuxRoot, nil)
	archPayload := []byte("test package")

	for _, tc := range []struct {
		name, current, osID, arch, installed string
		check, root, badDigest, noHistory    bool
		before, after, answer                string
		wantDownload, wantMessage, wantErr   string
		wantCommands                         []string
	}{
		{name: "same version", current: "1.9.1", wantMessage: "No update"},
		{name: "newer numeric version", current: "1.10.0", wantMessage: "No update"},
		{name: "development build", current: "devel", wantErr: "cannot compare"},
		{name: "NixOS", osID: "nixos", wantMessage: "nixos-rebuild switch"},
		{name: "check only", osID: "arch", check: true, wantMessage: archAsset},
		{name: "no arch package", osID: "arch", arch: "arm64", wantErr: "no package"},
		{name: "root refused", osID: "arch", root: true, wantErr: "regular user"},
		{name: "changelog unavailable", osID: "arch", noHistory: true, wantErr: "fetch changelog"},
		{name: "bad digest", osID: "arch", badDigest: true, wantDownload: archAsset, wantErr: "verification"},
		{name: "Arch upgrade and restart", osID: "arch", wantDownload: archAsset, before: "old", after: "old", answer: "yes\n", wantCommands: []string{"sudo pacman -U " + archAsset, "sudo systemctl try-restart " + updateUnit}},
		{name: "pacman confirmation declined", osID: "arch", installed: "1.8.0", wantDownload: archAsset, before: "old", after: "old", wantErr: "was not installed", wantCommands: []string{"sudo pacman -U " + archAsset}},
		{name: "Linux archive and defer restart", osID: "debian", wantDownload: linuxAsset, before: "old", after: "old", wantMessage: "Restart deferred", wantCommands: []string{"sudo ./install.sh"}},
		{name: "already restarted", osID: "arch", wantDownload: archAsset, before: "old", after: "new", wantMessage: "No service restart", wantCommands: []string{"sudo pacman -U " + archAsset}},
		{name: "not running", osID: "arch", wantDownload: archAsset, before: "old", wantMessage: "No service restart", wantCommands: []string{"sudo pacman -U " + archAsset}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asset := func(name string, payload []byte) updateAsset {
				return updateAsset{Name: name, Size: int64(len(payload)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(payload))}
			}
			archInfo := asset(archAsset, archPayload)
			if tc.badDigest {
				archInfo.Digest = "sha256:" + strings.Repeat("0", 64)
			}

			releaseJSON, err := json.Marshal(updateRelease{
				updateNote: updateNote{Tag: tag, Body: "Latest release notes"},
				Assets:     []updateAsset{archInfo, asset(linuxAsset, linuxPayload)},
			})
			if err != nil {
				t.Fatal(err)
			}

			var commands []string
			var downloaded string
			var out bytes.Buffer
			probes := 0
			u := updater{
				client: &http.Client{Transport: updateTransport(func(req *http.Request) (*http.Response, error) {
					var payload []byte
					switch req.URL.String() {
					case updateAPI:
						payload = releaseJSON
					case updateNotesURL(1):
						if tc.noHistory {
							return &http.Response{StatusCode: http.StatusTooManyRequests, Body: http.NoBody}, nil
						}

						payload = []byte(`[{"tag_name":"v1.8.1","body":"Intermediate release notes"}]`)
					case updateDownload + tag + "/" + archAsset:
						downloaded, payload = archAsset, archPayload
					case updateDownload + tag + "/" + linuxAsset:
						downloaded, payload = linuxAsset, linuxPayload
					default:
						return nil, fmt.Errorf("unexpected URL: %s", req.URL)
					}

					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(payload))}, nil
				})},
				in:     strings.NewReader(tc.answer),
				out:    &out,
				readOS: func() (string, error) { return tc.osID, nil },
				invocation: func() (string, error) {
					probes++
					if probes == 1 {
						return tc.before, nil
					}
					return tc.after, nil
				},
				installedVersion: func() (string, error) {
					if tc.installed != "" {
						return tc.installed, nil
					}
					return "1.9.1", nil
				},
				run: func(dir, name string, args ...string) error {
					if !strings.Contains(out.String(), "Intermediate release notes\n\nv1.9.1\nLatest release notes") {
						t.Fatalf("changelog was not shown before invoking %s: %q", name, out.String())
					}

					if args[0] == "pacman" {
						data, err := os.ReadFile(args[2])
						if err != nil || !bytes.Equal(data, archPayload) {
							t.Fatalf("package content: %q, %v", data, err)
						}
						args[2] = filepath.Base(args[2])
					}
					if args[0] == "./install.sh" {
						info, err := os.Stat(filepath.Join(dir, "install.sh"))
						if err != nil || info.Mode().Perm() != 0700 {
							t.Fatalf("installer missing or not executable: %v, %v", info, err)
						}
					}

					commands = append(commands, name+" "+strings.Join(args, " "))
					return nil
				},
			}

			current, arch, euid := tc.current, tc.arch, 1000
			if current == "" {
				current = "1.8.0"
			}
			if arch == "" {
				arch = "amd64"
			}
			if tc.root {
				euid = 0
			}

			err = u.update(current, arch, tc.check, euid)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}
			if downloaded != tc.wantDownload || !reflect.DeepEqual(commands, tc.wantCommands) || !strings.Contains(out.String(), tc.wantMessage) {
				t.Fatalf("downloaded %q, commands %v, output %q; want %q, %v and %q", downloaded, commands, out.String(), tc.wantDownload, tc.wantCommands, tc.wantMessage)
			}
		})
	}
}

func TestExtractUpdateArchiveRejectsUnsafeEntries(t *testing.T) {
	const root = "release"
	for _, header := range []*tar.Header{
		{Name: root + "/../escape", Typeflag: tar.TypeReg},
		{Name: "/escape", Typeflag: tar.TypeReg},
		{Name: root + "/link", Typeflag: tar.TypeSymlink, Linkname: "/tmp"},
		{Name: root + "/link", Typeflag: tar.TypeLink, Linkname: "install.sh"},
	} {
		t.Run(header.Name, func(t *testing.T) {
			archive := filepath.Join(t.TempDir(), "release.tar.gz")
			if err := os.WriteFile(archive, updateTestArchive(t, root, header), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := extractUpdateArchive(archive, root); err == nil {
				t.Fatal("unsafe archive entry was accepted")
			}
		})
	}
}

func TestUpdateOSIDAndDaemonInvocation(t *testing.T) {
	id, err := updateOSID("NAME=\"NixOS\"\nID=\"nixos\"\nID_LIKE=linux\n")
	if err != nil || id != "nixos" {
		t.Fatalf("ID = %q, %v", id, err)
	}

	for data, want := range map[string]string{
		"MainPID=123\nLoadState=loaded\nInvocationID=abc\n": "abc",
		"MainPID=0\nLoadState=loaded\nInvocationID=abc\n":   "",
		"LoadState=not-found\n":                             "",
	} {
		got, err := parseDaemonInvocation(data)
		if err != nil || got != want {
			t.Fatalf("parseDaemonInvocation(%q) = %q, %v; want %q", data, got, err, want)
		}
	}
}

func updateTestArchive(t *testing.T, root string, extra *tar.Header) []byte {
	t.Helper()

	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"install.sh", "SHA256SUMS", "tailscale-multitaild", "tsmultitail", updateUnit} {
		if err := tw.WriteHeader(&tar.Header{Name: root + "/" + name, Typeflag: tar.TypeReg, Mode: 0666}); err != nil {
			t.Fatal(err)
		}
	}
	if extra != nil {
		if err := tw.WriteHeader(extra); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

func TestReleaseChangelog(t *testing.T) {
	latest := updateNote{Tag: "v1.12.0", Body: "Latest \x1b[31mnotes\u202e"}
	first := make([]updateNote, updateNotePageSize)
	copy(first, []updateNote{
		{Tag: "v1.11.0", Body: "Later intermediate notes"},
		{Tag: "v1.8.0", Body: "Older notes"},
		{Tag: "v1.9.0", Body: "Installed version"},
		{Tag: "v1.11.1-rc.1", Body: "Prerelease notes"},
		{Tag: "v1.11.1", Body: "Draft notes", Draft: true},
		{Tag: "v1.11.2", Body: "Marked prerelease", Prerelease: true},
		{Tag: "v1.13.0", Body: "Beyond target"},
		{Tag: "v1.12.0", Body: "Duplicate target"},
	})
	second := []updateNote{{Tag: "v1.10.0", Body: "Earlier intermediate notes"}, {Tag: "v1.11.0", Body: "Duplicate intermediate"}}

	client := &http.Client{Transport: updateTransport(func(req *http.Request) (*http.Response, error) {
		var page []updateNote
		switch req.URL.String() {
		case updateNotesURL(1):
			page = first
		case updateNotesURL(2):
			page = second
		default:
			return nil, fmt.Errorf("unexpected URL: %s", req.URL)
		}

		data, err := json.Marshal(page)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}

	notes, err := releaseChangelog(client, "v1.9.0", latest)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	printChangelog(&out, "v1.9.0", latest.Tag, notes)
	want := "\nChangelog (v1.9.0 → v1.12.0):\n\nv1.10.0\nEarlier intermediate notes\n\nv1.11.0\nLater intermediate notes\n\nv1.12.0\nLatest [31mnotes\n\n"
	if out.String() != want {
		t.Fatalf("changelog = %q, want %q", out.String(), want)
	}
}
