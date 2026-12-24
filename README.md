# sldist

<sub>Part of **[Sunlight Linux](https://github.com/sunlightlinux)** · [slinit](https://github.com/sunlightlinux/slinit) · [slpam](https://github.com/sunlightlinux/slpam) · [slinstaller](https://github.com/sunlightlinux/slinstaller) · [slkernel](https://github.com/sunlightlinux/slkernel) · [slpkgs](https://github.com/sunlightlinux/slpkgs) · [slxbps](https://github.com/sunlightlinux/slxbps) · **sldist** · [sldocs](https://github.com/sunlightlinux/sldocs) · [.github](https://github.com/sunlightlinux/.github) · [slmanifests](https://github.com/sunlightlinux/slmanifests) · [ci](https://github.com/sunlightlinux/ci)</sub>

Builds the images of Sunlight Linux from their definitions: one
directory per image under `images/`, with an `image.yaml` that says what
goes in and what comes out, and one command, `sldist`, that turns it into
the image.

Everything in an image comes from xbps packages: the root is installed
with `xbps-install` from the repositories the definition names, and the
tools that put an ISO together are installed the same way into a
directory of their own. The build host needs `xbps` and nothing else.

| Image | Type | What it is |
|---|---|---|
| [`live-minimal`](images/live-minimal/image.yaml) | ISO, UEFI | a console live medium: root logged in on the console, [slinstaller](https://github.com/sunlightlinux/slinstaller) started there |
| [`live-kde-minimal`](images/live-kde-minimal/image.yaml) | ISO, UEFI | a KDE Plasma (Wayland) live medium with slinstaller's Minimal KDE packages: the user `live` logged in by SDDM, the installer in Konsole at login and in the menu |
| [`container-base`](images/container-base/image.yaml) | OCI | the smallest useful Sunlight container: the base userland and xbps, set up for the Sunlight mirror and Void; no kernel, no init, no manuals or translations |
| [`wsl-base`](images/wsl-base/image.yaml) | WSL | Sunlight Linux for the Windows Subsystem for Linux: the base userland, xbps, sudo and slinit as the service manager; the first shell creates the user; no translations or udev hardware database |

The version of each image is in its `image.yaml`; `sldist check` prints
it, as part of the name the built file will have.

Files that more than one image needs are kept once, under `overlays/`:
`live-console` (root logged in on the consoles, slinstaller started on
the one the boot entry names), `live-kde` (SDDM's autologin, the
installer's launcher, NetworkManager in place of dhcpcd, PipeWire, and
no sleep or screen lock while an install runs unattended),
`container` (xbps pointed at the Sunlight mirror) and `wsl` (slinit
started beside WSL's init, a `boot` with only the services the
administrator enabled, the program that creates the user, sudo for
wheel).

## Published images

The two live images are published on the Sunlight mirror, each with its
checksum and its manifest:

<https://repo-default.ionutnechita.ro/iso/>

| File | What it is |
|---|---|
| `live-minimal-<version>-x86_64.iso` | the console live medium |
| `live-kde-minimal-<version>-x86_64.iso` | the KDE Plasma live medium |
| `<name>.iso.sha256` | the image's SHA-256, in `sha256sum` format |
| `<name>.manifest.json` | the kernel, the repositories and every package in the image, with versions |

```sh
sha256sum -c live-minimal-2026.12.2-x86_64.iso.sha256
```

The checksum file comes from the same server as the image, so it shows
a damaged download, not a replaced one; the images are not signed.
What is there on a given day is in the listing: on 2026-12-24 it was
version 2026.12.2 of both, built on 2026-12-19 with the kernel
`7.3.0-lowlatency-sunlight-nf14` (from the manifests). The container
and WSL images are not published there.

## Usage

```sh
go build -o sldist ./cmd/sldist
./sldist check                         # every images/*/image.yaml
sudo ./sldist build images/live-minimal
```

`check` takes image directories too (`./sldist check images/container-base`)
and prints one line for each definition that is good:

```
ok images/container-base: oci container-base-2026.12.0-x86_64, 21 packages
```

It needs neither root nor xbps. `sldist version` prints the version the
binary was built with (`dev` for the plain `go build` above), and
`sldist help` the three commands.

`build` takes one image directory and prints the path of the image it
made. It runs as root on a Sunlight (or Void) machine: it installs into a
root directory, runs `chroot` and makes bind mounts. It writes to
`./work` (the roots and a package cache kept between builds) and to
`./out`:

| File | |
|---|---|
| `<name>-<version>-<arch>.iso` | an ISO image |
| `<name>-<version>-<arch>.oci.tar` | a container image, as an OCI archive |
| `<name>-<version>-<arch>.wsl` | a WSL distribution |
| `….sha256` | its SHA-256, in `sha256sum`'s format |
| `<name>-<version>-<arch>.manifest.json` | the kernel (of an ISO), the name a container image is loaded as, the repositories, the `noextract` patterns and every package in the image, with versions |

| Flag | Default | |
|---|---|---|
| `-work` | `work` | work directory |
| `-out` | `out` | output directory |
| `-repo` | none | a repository searched ahead of the image's own, e.g. a mirror on the LAN: an http(s) URL or an absolute path; repeatable |
| `-keys` | `/var/db/xbps/keys` | the xbps signing keys the build trusts; they are copied into the roots |

The host's own repository configuration is ignored: an image is built
from the repositories it names (and `-repo`), and nothing else.

## How an ISO is built

1. **Root**: `xbps-install -S -i -r <root>` of the packages and their
   dependencies; then the overlays (an absolute symlink in one must lead
   to a file in the image), the users, the services to enable (linked into
   `/etc/slinit.d/boot.d`, as `slinitctl enable` would), the hostname, an
   empty `/etc/machine-id` (slinit-services writes one at first boot) and
   root's password locked.
2. **Live initramfs**: dracut with `dmsquash-live`, run in the root, so
   that the kernel modules and dracut's own modules are the image's.
3. **Tools root**: `squashfs-tools`, `xorriso`, `mtools`, `dosfstools`
   and `grub-x86_64-efi`, installed into a second root.
4. **ISO**, in the tools root: a zstd squashfs of the root, a standalone
   GRUB (`BOOTX64.EFI`) on a small FAT image, and `xorriso`, which makes
   that image the El Torito EFI boot image and a GPT partition, so the
   ISO boots from a CD and from a USB stick. UEFI only, like Sunlight.

The live system boots the squashfs with dracut's `dmsquash-live`, found by
the ISO's volume label, with a writable overlay in memory.

## How a container image is built

1. **Root**, as for an ISO (no services, no hostname: a container runs no
   init, and its runtime names it).
2. **Layer**: the root packed, in sldist itself, as one gzip'd tar: owners
   by number, hard links kept as links, file capabilities and other
   extended attributes kept (but not the build host's SELinux label).
3. **Archive**: an OCI image layout in a tar (what `podman save --format
   oci-archive` writes): the layer, the image configuration (`cmd`,
   `env`, labels), the manifest and `index.json`, which names the image
   `<repository>:<version>`. A docker-style `manifest.json` in the same
   tar lets `docker load` read it too.

```sh
podman load -i out/container-base-2026.12.0-x86_64.oci.tar
podman run --rm -it sunlightlinux/container-base:2026.12.0
skopeo copy oci-archive:out/container-base-2026.12.0-x86_64.oci.tar docker://<registry>/sunlightlinux/container-base:2026.12.0
```

## How a WSL distribution is built

1. **Root**, as for an ISO, without a kernel (WSL boots its own) and
   without a hostname (WSL names it after the Windows machine).
2. **WSL's files**: `/etc/wsl-distribution.conf` (the name WSL gives the
   distribution, and the program it runs at the first shell) and
   `/etc/wsl.conf` (the command it runs at every start), both written
   from the `wsl` section. `/etc/resolv.conf` is taken out: WSL writes
   its own. A root with a kernel, without `/bin/sh`, or without the
   programs the two files name is refused.
3. **Archive**: the root as a gzip'd tar, packed as a container layer is,
   named `.wsl`.

WSL 2.4.4 or later installs it, from PowerShell or by opening the file in
Explorer:

```powershell
wsl --install --from-file wsl-base-2026.12.0-x86_64.wsl
wsl -d SunlightLinux
```

The first shell asks for a user name and a password and creates the
account (uid 1000, in `wheel`, which sudo allows); WSL logs it in from
then on. WSL's init is PID 1: `/usr/libexec/sldist/wsl-boot`, the `[boot]`
command, starts slinit beside it with `-m` (the system's service manager
without being PID 1), and `/etc/slinit.d/boot` starts the journal and
what is enabled in `/etc/slinit.d/boot.d`, and nothing that WSL has done
already (the mounts, udev, the network, the consoles):

```sh
sudo slinitctl enable sshd
```

## image.yaml

```yaml
name: live-minimal            # lower case, digits, '-'
description: …
type: iso                     # iso, oci or wsl
version: "2026.12.0"          # a string; quote it
arch: x86_64
repos:                        # in order: xbps takes a package from the first that has it;
                              # http(s) URLs or absolute paths
  - https://repo-default.ionutnechita.ro/current
  - https://repo-default.voidlinux.org/current
packages: [sunlight-base, slinstaller, dracut]
noextract:                    # optional: files of the packages left out, xbps.d(5) patterns;
  - /usr/share/man/*          # also written to the image's /etc/xbps.d, so later installs
  - "!/usr/share/man/man1/x.1" # leave out the same; '!' brings a file back
services: []                  # slinit services to enable
hostname: sunlight-live       # optional
overlays:                     # optional: directories copied over the root, in order
  - ../../overlays/live-console
users:                        # optional: accounts, created after the overlays
  - name: live
    fullname: Live User       # optional
    groups: [wheel, audio, video]   # optional; each must exist in the image
    shell: /bin/bash          # optional; /bin/bash by default
    password: empty           # empty or locked; a live medium has no secret to hold
plasma:                       # optional, for a KDE Plasma image
  dark: true                  # Breeze Dark by default, as slinstaller sets it
iso:
  label: SUNLIGHT             # the volume label, A-Z 0-9 _
  cmdline: fbcon=nodefer      # added to every entry
  entries:                    # GRUB menu; the first is the default
    - title: Install Sunlight Linux  [VGA console]
      console: vga            # vga or serial: the one that becomes /dev/console
      args: sldist.installer=tty1
```

A container image has an `oci` section instead of `iso`, and no
`services`, `hostname` or `plasma`:

```yaml
type: oci
version: "2026.12.0"          # also the tag: letters, digits, _ . - only
oci:
  repository: sunlightlinux/container-base   # no registry, no tag
  cmd: [/bin/bash]            # and/or entrypoint: exec form
  env: [LANG=C.UTF-8]         # PATH gets the usual value unless set here
  workdir: /root              # optional; / by default
  user: app                   # optional; root by default
  labels:                     # optional; added to org.opencontainers.image.*
    org.opencontainers.image.source: https://github.com/sunlightlinux/sldist
```

A WSL distribution has a `wsl` section, and no `hostname` or `plasma`:

```yaml
type: wsl
wsl:
  name: SunlightLinux         # the distribution's name in WSL: letters, digits, . _ -
  oobe: /usr/libexec/wsl/oobe # optional: run as root at the first shell, in
                              # /usr/lib/wsl or /usr/libexec/wsl; WSL then starts as uid 1000
  boot: /usr/libexec/sldist/wsl-boot   # optional: run as root at every start
```

A key `sldist` does not know is an error, not something it ignores.
`sldist check` reads every definition and its overlay without building.

## Development

```sh
gofmt -l . && go vet ./... && go test ./...
```

The `Jenkinsfile` runs these on a Sunlight build machine for every branch
and pull request, with `sldist check` and shellcheck on the overlays'
scripts. It builds no image: a build runs as root, and the agents do not.

The unit tests need neither root nor xbps. A build is tested by booting
its ISO in QEMU with OVMF (UEFI firmware), by loading its container
image with podman and running it, or by installing its `.wsl` with WSL.

Commits are signed off (`git commit -s`).

## Licence

Apache 2.0; see [LICENSE](LICENSE).
