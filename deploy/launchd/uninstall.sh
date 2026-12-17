#!/bin/sh
# Remove the SpliceCache launchd agent of the current user.
#
#   uninstall.sh [--prefix DIR] [--remove-binaries]
#
#   --prefix DIR        where install.sh put the binaries (default: ~/.local)
#   --remove-binaries   also delete DIR/bin/splicecache-server and
#                       DIR/bin/splicecache-cli
#
# Unloading the agent stops the server with SIGTERM, so requests in progress
# may finish within the grace period. Configuration files, logs in
# ~/Library/Logs/SpliceCache and ~/Library/Application Support/SpliceCache
# are left in place.
set -eu

LABEL=com.snclabs.splicecache

usage() {
	sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//'
}

die() {
	echo "uninstall.sh: $*" >&2
	exit 1
}

prefix=$HOME/.local
remove_binaries=0
while [ $# -gt 0 ]; do
	case $1 in
	--prefix)
		[ $# -ge 2 ] || die "--prefix needs a directory"
		prefix=$2
		shift
		;;
	--remove-binaries)
		remove_binaries=1
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		die "unknown argument: $1 (try --help)"
		;;
	esac
	shift
done

[ "$(uname -s)" = Darwin ] || die "this script is for macOS (launchd)"

plist=$HOME/Library/LaunchAgents/$LABEL.plist
domain=gui/$(id -u)

if launchctl print "$domain/$LABEL" >/dev/null 2>&1; then
	launchctl bootout "$domain/$LABEL" 2>/dev/null || true
	n=60
	while launchctl print "$domain/$LABEL" >/dev/null 2>&1; do
		n=$((n - 1))
		[ "$n" -gt 0 ] || die "the agent did not unload within 60 seconds"
		sleep 1
	done
	echo "unloaded $LABEL"
else
	echo "$LABEL is not loaded"
fi

if [ -f "$plist" ]; then
	rm -f "$plist"
	echo "removed $plist"
fi

if [ "$remove_binaries" -eq 1 ]; then
	for f in "$prefix/bin/splicecache-server" "$prefix/bin/splicecache-cli"; do
		if [ -f "$f" ]; then
			rm -f "$f"
			echo "removed $f"
		fi
	done
fi

echo "kept: configuration files, $HOME/Library/Logs/SpliceCache, $HOME/Library/Application Support/SpliceCache"
