#!/bin/sh
# Install SpliceCache as a per-user launchd agent on macOS. Run as the user
# who will own the server; no administrator rights are needed.
#
#   install.sh [--bin-dir DIR] [--prefix DIR] [--config FILE] [--no-load]
#
#   --bin-dir DIR   folder holding splicecache-server and splicecache-cli
#                   (default: the parent of this script's folder, which is
#                   where a release archive puts them)
#   --prefix DIR    the binaries are copied to DIR/bin (default: ~/.local)
#   --config FILE   run with this configuration file instead of demo mode
#   --no-load       write the files but do not load the agent
#
# What it does:
#   - copies both binaries to <prefix>/bin
#   - writes ~/Library/LaunchAgents/com.snclabs.splicecache.plist from the
#     template next to this script
#   - creates ~/Library/Logs/SpliceCache and
#     ~/Library/Application Support/SpliceCache
#   - loads the agent, which starts the server now and at every login
#   - never creates, replaces or edits a configuration file
#
# Running it again upgrades the binaries and restarts the agent.
set -eu

HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
LABEL=com.snclabs.splicecache

usage() {
	sed -n '2,23p' "$0" | sed 's/^# \{0,1\}//'
}

die() {
	echo "install.sh: $*" >&2
	exit 1
}

bin_dir=$(dirname "$HERE")
prefix=$HOME/.local
config=""
load=1
while [ $# -gt 0 ]; do
	case $1 in
	--bin-dir)
		[ $# -ge 2 ] || die "--bin-dir needs a directory"
		bin_dir=$2
		shift
		;;
	--prefix)
		[ $# -ge 2 ] || die "--prefix needs a directory"
		prefix=$2
		shift
		;;
	--config)
		[ $# -ge 2 ] || die "--config needs a file"
		config=$2
		shift
		;;
	--no-load)
		load=0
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
[ "$(id -u)" -ne 0 ] || die "run this script as the user who will own the server, not as root"
for f in "$bin_dir/splicecache-server" "$bin_dir/splicecache-cli"; do
	[ -f "$f" ] || die "$f was not found; pass --bin-dir DIR"
done
template=$HERE/$LABEL.plist
[ -f "$template" ] || die "$template was not found"

if [ -n "$config" ]; then
	[ -f "$config" ] || die "the configuration file does not exist: $config"
	config=$(CDPATH='' cd -- "$(dirname -- "$config")" && pwd)/$(basename -- "$config")
	option=--config
	value=$config
else
	option=--mode
	value=demo
fi

agents=$HOME/Library/LaunchAgents
logs=$HOME/Library/Logs/SpliceCache
work="$HOME/Library/Application Support/SpliceCache"
plist=$agents/$LABEL.plist
domain=gui/$(id -u)

mkdir -p "$prefix/bin" "$agents" "$logs" "$work"
prefix=$(CDPATH='' cd -- "$prefix" && pwd)
install -m 0755 "$bin_dir/splicecache-server" "$prefix/bin/splicecache-server"
install -m 0755 "$bin_dir/splicecache-cli" "$prefix/bin/splicecache-cli"
echo "installed $prefix/bin/splicecache-server and $prefix/bin/splicecache-cli"
"$prefix/bin/splicecache-server" version | head -n 1

# Escape a value for XML text, then for the replacement side of sed "s|..|..|".
escape() {
	printf '%s' "$1" |
		sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' |
		sed -e 's/[\\&|]/\\&/g'
}

tmp=$plist.tmp.$$
sed \
	-e "s|@SERVER@|$(escape "$prefix/bin/splicecache-server")|g" \
	-e "s|@OPTION@|$(escape "$option")|g" \
	-e "s|@VALUE@|$(escape "$value")|g" \
	-e "s|@WORK_DIR@|$(escape "$work")|g" \
	-e "s|@LOG_DIR@|$(escape "$logs")|g" \
	"$template" >"$tmp"
if command -v plutil >/dev/null 2>&1; then
	plutil -lint "$tmp" >/dev/null || {
		rm -f "$tmp"
		die "the generated property list is not valid"
	}
fi
chmod 0644 "$tmp"

# Unload a previous version before replacing its file. Unloading stops the
# server with SIGTERM and can take up to ExitTimeOut seconds.
if launchctl print "$domain/$LABEL" >/dev/null 2>&1; then
	launchctl bootout "$domain/$LABEL" 2>/dev/null || true
	n=60
	while launchctl print "$domain/$LABEL" >/dev/null 2>&1; do
		n=$((n - 1))
		[ "$n" -gt 0 ] || die "the previous agent did not unload within 60 seconds"
		sleep 1
	done
fi
mv "$tmp" "$plist"
echo "wrote $plist"

if [ "$load" -eq 1 ]; then
	launchctl bootstrap "$domain" "$plist"
	echo "loaded $LABEL; the server starts now and at every login"
fi

cat <<EOF

Logs:    $logs/splicecache.err.log
Status:  launchctl print $domain/$LABEL
         $prefix/bin/splicecache-cli health
Stop:    launchctl bootout $domain/$LABEL
Start:   launchctl bootstrap $domain "$plist"
Remove:  $HERE/uninstall.sh
EOF
case ":$PATH:" in
*":$prefix/bin:"*) ;;
*) echo "Note: $prefix/bin is not on your PATH." ;;
esac
