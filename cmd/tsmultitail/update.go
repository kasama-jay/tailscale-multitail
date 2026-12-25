package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const updateUnit = "tailscale-multitail.service"

type updater struct {
	client           *http.Client
	in               io.Reader
	out              io.Writer
	readOS           func() (string, error)
	run              func(dir, name string, args ...string) error
	invocation       func() (string, error)
	installedVersion func() (string, error)
}

func updateCmd(args []string) {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fs.Bool("check", false, "check for an update without installing it")
	parse(fs, args)
	if fs.NArg() != 0 {
		die("usage: tsmultitail update [--check]")
	}

	u := updater{
		client:     updateHTTPClient(),
		in:         os.Stdin,
		out:        os.Stdout,
		readOS:     readUpdateOS,
		invocation: daemonInvocation,
		installedVersion: func() (string, error) {
			data, err := exec.Command("/usr/bin/tsmultitail", "--version").Output()
			return strings.TrimSpace(string(data)), err
		},
		run: func(dir, name string, args ...string) error {
			cmd := exec.Command(name, args...)
			cmd.Dir = dir
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			return cmd.Run()
		},
	}

	if err := u.update(version, runtime.GOARCH, *check, os.Geteuid()); err != nil {
		die("update: %v", err)
	}
}

func (u updater) update(current, arch string, check bool, euid int) error {
	current = "v" + strings.TrimPrefix(current, "v")
	if !semver.IsValid(current) {
		return fmt.Errorf("cannot compare installed version %q; use a versioned build", current[1:])
	}

	release, err := latestUpdateRelease(u.client)
	if err != nil {
		return err
	}

	if semver.Compare(current, release.Tag) >= 0 {
		fmt.Fprintf(u.out, "No update available (installed %s, latest %s).\n", current, release.Tag)
		return nil
	}

	fmt.Fprintf(u.out, "Update available: %s → %s.\n", current, release.Tag)
	notes, err := releaseChangelog(u.client, current, release.updateNote)
	if err != nil {
		return err
	}

	printChangelog(u.out, current, release.Tag, notes)
	osID, err := u.readOS()
	if err != nil {
		return err
	}

	if osID == "nixos" {
		fmt.Fprintln(u.out, "NixOS: update your tailscale-multitail flake input or package pin, then apply it with `sudo nixos-rebuild switch` (pass `--flake` if needed).")
		return nil
	}

	asset, err := release.assetFor(osID, arch)
	if err != nil {
		return err
	}

	if check {
		fmt.Fprintf(u.out, "Release asset: %s. Run `tsmultitail update` to install it.\n", asset.Name)
		return nil
	}

	if euid == 0 {
		return errors.New("run tsmultitail update as a regular user; it invokes sudo only for installation and any requested restart")
	}

	dir, err := os.MkdirTemp("", "tsmultitail-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	if osID != "arch" {
		fmt.Fprintf(u.out, "Using the Linux release archive on %s.\n", osID)
	}

	fmt.Fprintf(u.out, "Downloading and verifying %s…\n", asset.Name)
	archive := filepath.Join(dir, asset.Name)
	if err := downloadUpdate(u.client, release.Tag, asset, archive); err != nil {
		return err
	}

	if osID != "arch" {
		dir, err = extractUpdateArchive(archive, strings.TrimSuffix(asset.Name, ".tar.gz"))
		if err != nil {
			return fmt.Errorf("extract release archive: %w", err)
		}
	}

	before, beforeErr := u.invocation()
	if osID == "arch" {
		fmt.Fprintf(u.out, "Installing with sudo pacman -U %s.\n", asset.Name)
		err = u.run("", "sudo", "pacman", "-U", archive)
	} else {
		fmt.Fprintln(u.out, "Installing the Linux release with sudo ./install.sh.")
		err = u.run(dir, "sudo", "./install.sh")
	}

	if err != nil {
		return fmt.Errorf("installer failed: %w", err)
	}

	// An installer can exit successfully without upgrading (for example, if
	// the user declines pacman's confirmation). Never restart in that case.
	installed, err := u.installedVersion()
	if err != nil {
		return fmt.Errorf("could not confirm installed version; service was not restarted: %w", err)
	}
	if "v"+installed != release.Tag {
		return fmt.Errorf("%s was not installed (found %q); service was not restarted", release.Tag, installed)
	}

	return u.maybeRestart(before, beforeErr)
}

func readUpdateOS() (string, error) {
	data, err := os.ReadFile("/etc/os-release")
	if errors.Is(err, os.ErrNotExist) {
		data, err = os.ReadFile("/usr/lib/os-release")
	}
	if err != nil {
		return "", fmt.Errorf("identify OS from os-release: %w", err)
	}

	return updateOSID(string(data))
}

func updateOSID(data string) (string, error) {
	for line := range strings.SplitSeq(data, "\n") {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "ID="); ok {
			id = strings.Trim(strings.TrimSpace(id), `"'`)
			if id != "" {
				return id, nil
			}
		}
	}

	return "", errors.New("os-release has no ID; refusing to guess an installation method")
}

func daemonInvocation() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	data, err := exec.CommandContext(ctx, "systemctl", "show", "--property=LoadState,MainPID,InvocationID", updateUnit).Output()
	if err != nil {
		return "", err
	}

	return parseDaemonInvocation(string(data))
}

func parseDaemonInvocation(data string) (string, error) {
	properties := make(map[string]string)
	for line := range strings.SplitSeq(data, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			properties[key] = value
		}
	}

	if properties["LoadState"] == "not-found" {
		return "", nil
	}

	pid, err := strconv.ParseUint(properties["MainPID"], 10, 32)
	if err != nil {
		return "", errors.New("systemd did not report the service's main PID")
	}
	if pid == 0 {
		return "", nil
	}

	if id := properties["InvocationID"]; id != "" && id != strings.Repeat("0", 32) {
		return id, nil
	}

	return "", errors.New("systemd did not report the running service's invocation ID")
}

func (u updater) maybeRestart(before string, beforeErr error) error {
	after, err := u.invocation()
	if err != nil {
		fmt.Fprintf(u.out, "Installed, but could not check %s (%v). If it is running, use `sudo systemctl try-restart %s` to load the update.\n", updateUnit, err, updateUnit)
		return nil
	}
	if after == "" || (beforeErr == nil && before != after) {
		fmt.Fprintln(u.out, "Installed. No service restart is needed.")
		return nil
	}

	fmt.Fprintf(u.out, "Installed. Restart %s to load the update? This may interrupt tailnet connections. [y/N] ", updateUnit)
	answer, err := bufio.NewReader(u.in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("installed, but reading restart confirmation failed: %w", err)
	}

	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		if err := u.run("", "sudo", "systemctl", "try-restart", updateUnit); err != nil {
			return fmt.Errorf("installed, but restarting the service failed: %w", err)
		}
	default:
		fmt.Fprintf(u.out, "Restart deferred. Run `sudo systemctl try-restart %s` when ready.\n", updateUnit)
	}

	return nil
}
