# tailscale-multitail

Linux daemon that connects one host to multiple Tailscale tailnets using one
upstream `tsnet.Server` per profile, one host TUN, merged MagicDNS, synthetic
effective IPv4 addresses, and ordered raw-canonical IPv4 routing.

> v1 replaces normal host-wide `tailscaled`. Stop and disable `tailscaled`
> before starting this daemon.

## Build and test

Requires Go 1.27.4 or newer. See [dependency upgrade notes](docs/dependencies.md)
for upstream compatibility requirements.

```sh
go test ./...
make release-v1 V1_VERSION=1.0.0
```

Artifacts are written under `dist/tailscale-multitail_1.0.0_linux_amd64/`.
The pinned upstream version is recorded in `go.mod`.

## Install

### Arch Linux (x86_64)

Download the `.pkg.tar.zst` from the [GitHub release](https://github.com/kasama-jay/tailscale-multitail/releases)
and install it with `sudo pacman -U ./tailscale-multitail-1.1.6-1-x86_64.pkg.tar.zst`
(substitute the downloaded filename if different). To build the same package
locally, download the release's `PKGBUILD` into an empty directory and run
`makepkg -s` as a regular user with `base-devel` available. The recipe verifies
and repackages the release binaries; it does not require Go.

The package installs the systemd unit and provisions the `tsmultitail` group
and config directory. It does not write a config or start the daemon. Initialize
configuration with `sudo tsmultitail config init`, add profiles, and run
`sudo tsmultitail validate` and `sudo tsmultitail doctor` before enabling the
unit. Ensure `systemd-resolved` is active and native `tailscaled` is inactive
before starting multitail. For non-root live operations, add your user to the
`tsmultitail` group and log in again.

### Manual installation

Create the management group, install the binaries/unit, and initialize config:

```sh
sudo groupadd --system tsmultitail
sudo usermod -aG tsmultitail "$USER"
sudo install -m755 tailscale-multitaild tsmultitail /usr/bin/
sudo install -m644 tailscale-multitail.service /etc/systemd/system/
sudo tsmultitail config init
sudo tsmultitail profiles add work --hostname myhost-work
sudo tsmultitail profiles add home --hostname myhost-home
sudo systemctl daemon-reload
sudo systemctl enable --now tailscale-multitail
```

Authenticate a running profile without placing a key in argv or a file:

```sh
read -rsp 'Auth key: ' KEY; echo
printf '%s' "$KEY" | sudo tsmultitail profiles login work --auth-key-stdin
unset KEY
```

Interactive login is also supported; omit `--auth-key-stdin` and open the
returned URL. Profile order controls raw canonical-IP first-match selection.
Root may atomically rewrite config through the authenticated control socket
while the daemon runs; members of `tsmultitail` may use live status,
login/logout, and controlled restart but cannot rewrite root-owned config.
Changes to existing profiles and global settings take effect after:

```sh
tsmultitail daemon restart
```

Place global flags before the command, for example:

```sh
tsmultitail --socket /run/tailscale-multitail/control.sock status
```

Useful checks:

```sh
tsmultitail validate
tsmultitail doctor
tsmultitail status
```

## Runtime behavior

- strict versioned YAML config at `/etc/tailscale-multitail/config.yaml`;
- profile state and SQLite effective leases in
  `/var/lib/tailscale-multitail/`;
- root-owned control socket using `SO_PEERCRED`, with constrained
  `tsmultitail`-group operational authority;
- `multitail0`, routing table 552, and reserved rule priorities 5260–5269;
- effective A/PTR records plus profile-scoped DNS forwarding through
  systemd-resolved without claiming the default DNS route;
- IPv4 TCP, UDP, ICMP, fragmented traffic, bounded flow/fragment state, and
  fixed inter-profile forwarding denial;
- live withdrawal/reconciliation when a profile stops running.

Auth keys are accepted only from authorized stdin forwarding or profile
environment variables and are never written to YAML, SQLite, or status output.
`--debug-packets` is intended only for temporary diagnostics because it exposes
network metadata in logs.

NixOS deployments should generate the YAML declaratively and disable native
`services.tailscale`; do not use imperative config-mutation commands against a
store-backed `/etc` configuration. See [`docs/nix.md`](docs/nix.md) for the
bundled flake and NixOS module.

See `PLAN.md`, `docs/architecture.md`, `docs/command-line.md`,
`docs/operations.md`, and `docs/security-review.md` for detailed semantics,
operations, and security boundaries.

## Milestone 0.5 feasibility harness

The historical custom-TUN/LocalAPI gate remains available as
`tailscale-multitail-feasibility`. It is opt-in and requires disposable test
keys; see `docs/milestone_0.5_results.md` and the `milestone-0.5` branch.
