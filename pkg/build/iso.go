package build

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sunlightlinux/sldist/pkg/image"
)

// toolPackages are installed into the tools root, where the ISO is put
// together. The build host needs none of them.
var toolPackages = []string{
	"base-files", "dash", "coreutils", "libgcc",
	"squashfs-tools", "xorriso", "mtools", "dosfstools", "grub-x86_64-efi",
}

// liveDrivers go into the live initramfs whether or not the build host has
// the hardware: the disks, CD drives and buses a live medium is booted from.
var liveDrivers = []string{
	"virtio_blk", "virtio_pci", "virtio_scsi", "ahci", "ata_piix", "sd_mod",
	"nvme", "nvme_core", "sr_mod", "cdrom", "isofs", "usb_storage", "uas",
	"xhci_pci", "xhci_hcd", "ehci_pci", "squashfs", "overlay", "loop", "dm_mod",
}

// grubModules are built into BOOTX64.EFI, which carries no others.
var grubModules = []string{
	"part_gpt", "part_msdos", "fat", "iso9660", "normal", "linux", "configfile",
	"search", "search_label", "search_fs_uuid", "echo", "all_video", "gfxterm",
	"serial", "efi_gop", "test",
}

// liveArgs boot the squashfs on the ISO with dracut's dmsquash-live, with a
// writable overlay in memory.
func liveArgs(label string) string {
	return "root=live:CDLABEL=" + label +
		" rd.live.image rd.live.dir=LiveOS rd.live.squashimg=squashfs.img rd.overlay=1"
}

// grubConfig is the ISO's /boot/grub/grub.cfg. The console an entry names
// is listed last on its command line, which makes it /dev/console; the
// other one still gets the kernel's messages.
func grubConfig(img *image.Image) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s %s, built by sldist.\n", img.Name, img.Version)
	b.WriteString("set timeout=10\nset default=0\n")
	b.WriteString("serial --unit=0 --speed=115200\n")
	b.WriteString("terminal_input serial console\nterminal_output serial console\n")
	for _, e := range img.ISO.Entries {
		consoles := "console=ttyS0,115200 console=tty0"
		if e.Console == "serial" {
			consoles = "console=tty0 console=ttyS0,115200"
		}
		args := []string{liveArgs(img.ISO.Label), consoles}
		if img.ISO.Cmdline != "" {
			args = append(args, img.ISO.Cmdline)
		}
		if e.Args != "" {
			args = append(args, e.Args)
		}
		fmt.Fprintf(&b, "\nmenuentry \"%s\" {\n", e.Title)
		fmt.Fprintf(&b, "    linux /boot/vmlinuz %s\n", strings.Join(args, " "))
		b.WriteString("    initrd /boot/initramfs-live.img\n}\n")
	}
	return b.String()
}

// earlyConfig is embedded in BOOTX64.EFI: it finds the ISO by its label
// and hands over to the menu on it.
func earlyConfig(label string) string {
	return "search --no-floppy --set=root --label " + label + "\n" +
		"set prefix=($root)/boot/grub\n" +
		"configfile ($root)/boot/grub/grub.cfg\n"
}

// liveInitramfs builds the live initramfs in root, for kernel kver, and
// moves it to dst. dracut runs in the image so that the modules and the
// dracut modules are the image's own.
func (r *runner) liveInitramfs(root, kver, dst string) error {
	var m mounts
	defer m.release()
	if err := m.chrootFS(root); err != nil {
		return err
	}
	const tmp = "/tmp/initramfs-live.img"
	if err := r.run("chroot", root, "dracut", "--force", "--no-hostonly", "--no-hostonly-cmdline",
		"--add", "dmsquash-live",
		"--add-drivers", strings.Join(liveDrivers, " "),
		"--kver", kver, tmp); err != nil {
		return err
	}
	if err := m.release(); err != nil {
		return err
	}
	return moveFile(filepath.Join(root, tmp), dst)
}

// assembleISO puts root and the boot files together into an ISO at out,
// with the tools in tools. stage, inside tools, holds the ISO's tree.
func (r *runner) assembleISO(img *image.Image, root, tools, kver, initramfs, out string) error {
	stage := filepath.Join(tools, "stage")
	if err := removeAll(stage); err != nil {
		return err
	}
	for _, d := range []string{"boot/grub", "EFI/BOOT", "LiveOS"} {
		if err := os.MkdirAll(filepath.Join(stage, d), 0o755); err != nil {
			return err
		}
	}
	if err := copyFile(filepath.Join(root, "boot", "vmlinuz-"+kver), filepath.Join(stage, "boot/vmlinuz")); err != nil {
		return err
	}
	if err := moveFile(initramfs, filepath.Join(stage, "boot/initramfs-live.img")); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "boot/grub/grub.cfg"), []byte(grubConfig(img)), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tools, "early.cfg"), []byte(earlyConfig(img.ISO.Label)), 0o644); err != nil {
		return err
	}

	var m mounts
	defer m.release()
	if err := m.chrootFS(tools); err != nil {
		return err
	}
	if err := m.bind(root, filepath.Join(tools, "rootfs"), true); err != nil {
		return err
	}

	r.logf("squashfs of the root (this takes a while)")
	if err := r.run("chroot", tools, "mksquashfs", "/rootfs", "/stage/LiveOS/squashfs.img",
		"-noappend", "-comp", "zstd", "-quiet"); err != nil {
		return err
	}
	r.logf("GRUB for UEFI")
	if err := r.run("chroot", tools, "grub-mkstandalone",
		"--format=x86_64-efi",
		"--modules="+strings.Join(grubModules, " "),
		"--output=/stage/EFI/BOOT/BOOTX64.EFI",
		"boot/grub/grub.cfg=/early.cfg"); err != nil {
		return err
	}
	// The EFI system partition image: BOOTX64.EFI on a small FAT. xorriso
	// makes it the El Torito EFI image and, with -isohybrid-gpt-basdat, a
	// GPT partition, so the same ISO boots from a CD and from a USB stick.
	efi, err := os.Stat(filepath.Join(stage, "EFI/BOOT/BOOTX64.EFI"))
	if err != nil {
		return err
	}
	const mib = 1 << 20
	size := (efi.Size()/mib + 4) * mib
	if err := makeFile(filepath.Join(stage, "EFI/efiboot.img"), size); err != nil {
		return err
	}
	const efiimg = "/stage/EFI/efiboot.img"
	for _, c := range [][]string{
		{"mkfs.vfat", "-n", "SLBOOT", efiimg},
		{"mmd", "-i", efiimg, "::/EFI", "::/EFI/BOOT"},
		{"mcopy", "-i", efiimg, "/stage/EFI/BOOT/BOOTX64.EFI", "::/EFI/BOOT/BOOTX64.EFI"},
	} {
		if err := r.run("chroot", append([]string{tools}, c...)...); err != nil {
			return err
		}
	}
	r.logf("ISO")
	if err := r.run("chroot", tools, "xorriso", "-as", "mkisofs",
		"-volid", img.ISO.Label,
		"-e", "EFI/efiboot.img", "-no-emul-boot",
		"-isohybrid-gpt-basdat",
		"-o", "/image.iso", "/stage"); err != nil {
		return err
	}
	if err := m.release(); err != nil {
		return err
	}
	return moveFile(filepath.Join(tools, "image.iso"), out)
}

// makeFile creates a file of size zero bytes (sparse).
func makeFile(path string, size int64) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// moveFile renames src to dst, or copies and deletes it across filesystems.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := out.ReadFrom(in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}
