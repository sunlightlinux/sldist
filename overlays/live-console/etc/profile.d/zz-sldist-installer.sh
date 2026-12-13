# shellcheck shell=dash
# (Sourced by login shells: bash, or dash as sh. Both have local.)
# Starts slinstaller once, on the console the boot entry chose with
# sldist.installer=<tty> (tty1, ttyS0). The other consoles get a shell.
# Leaving the installer leaves a root shell; `slinstaller` runs it again.
sldist_installer_tty() {
	local cmdline a
	read -r cmdline < /proc/cmdline
	# The command line is one line of words: split on purpose.
	# shellcheck disable=SC2086
	for a in $cmdline; do
		case "$a" in
		sldist.installer=*) echo "${a#sldist.installer=}" ;;
		esac
	done
}

if [ "$(id -u)" = 0 ] && [ -t 0 ] && [ ! -e /run/sldist-installer-started ]; then
	sldist_tty=$(sldist_installer_tty)
	if [ -n "$sldist_tty" ] && [ "$(tty)" = "/dev/$sldist_tty" ]; then
		: > /run/sldist-installer-started
		slinstaller
		echo
		echo "The installer has exited. Run 'slinstaller' to start it again."
	fi
	unset sldist_tty
fi
unset -f sldist_installer_tty
