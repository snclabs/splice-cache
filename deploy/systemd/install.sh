#!/bin/sh
# Install SpliceCache as a systemd service. Run as root.
#
#   install.sh [--bin-dir DIR] [--no-enable]
#   install.sh --fix-permissions
#
#   --bin-dir DIR       folder holding splicecache-server and splicecache-cli
#                       (default: the parent of this script's folder, which is
#                       where a release archive puts them)
#   --no-enable         install only; do not enable the unit
#   --fix-permissions   only set owner, group and modes under /etc/splicecache
#                       (run it after creating or editing files there as root)
#
# What it does:
#   - copies both binaries to /usr/local/bin
#   - installs the unit, the sysusers entry and the tmpfiles entry
#   - creates the "splicecache" system account and the directories
#     /etc/splicecache (0750, root:splicecache), /var/lib/splicecache and
#     /var/log/splicecache
#   - never creates, replaces or edits a configuration or secret file
#   - never starts the service
#
# Running it again upgrades the binaries and the unit. A running service
# keeps the old binary until it is restarted.
set -eu

HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)

PREFIX_BIN=/usr/local/bin
ETC=/etc/splicecache
UNIT_DIR=/etc/systemd/system
SVC_USER=splicecache

usage() {
	sed -n '2,24p' "$0" | sed 's/^# \{0,1\}//'
}

die() {
	echo "install.sh: $*" >&2
	exit 1
}

bin_dir=$(dirname "$HERE")
enable=1
only_permissions=0
while [ $# -gt 0 ]; do
	case $1 in
	--bin-dir)
		[ $# -ge 2 ] || die "--bin-dir needs a directory"
		bin_dir=$2
		shift
		;;
	--no-enable)
		enable=0
		;;
	--fix-permissions)
		only_permissions=1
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

[ "$(id -u)" -eq 0 ] || die "run this script as root (for example with sudo)"

# The service user reads /etc/splicecache through its group and cannot write
# there. Contents are left alone; only owner, group and modes are set. Files
# lose access for "others" because the server refuses secret files that other
# users can read.
fix_permissions() {
	[ -d "$ETC" ] || return 0
	chown -R "root:$SVC_USER" "$ETC"
	find "$ETC" -type d -exec chmod 0750 {} +
	find "$ETC" -type f -exec chmod g+r,o-rwx {} +
}

if [ "$only_permissions" -eq 1 ]; then
	id "$SVC_USER" >/dev/null 2>&1 || die "the $SVC_USER account does not exist yet; run install.sh without options first"
	fix_permissions
	echo "set owner root:$SVC_USER and modes under $ETC"
	exit 0
fi

command -v systemctl >/dev/null 2>&1 || die "systemctl was not found; this host does not use systemd"
for f in "$bin_dir/splicecache-server" "$bin_dir/splicecache-cli"; do
	[ -f "$f" ] || die "$f was not found; pass --bin-dir DIR"
done
for f in splicecache.service splicecache.sysusers.conf splicecache.tmpfiles.conf; do
	[ -f "$HERE/$f" ] || die "$HERE/$f was not found"
done

# Binaries. "install" replaces the destination file instead of writing into
# it, so a running server keeps the binary it was started from.
install -d -m 0755 "$PREFIX_BIN"
install -m 0755 "$bin_dir/splicecache-server" "$PREFIX_BIN/splicecache-server"
install -m 0755 "$bin_dir/splicecache-cli" "$PREFIX_BIN/splicecache-cli"
echo "installed $PREFIX_BIN/splicecache-server and $PREFIX_BIN/splicecache-cli"
"$PREFIX_BIN/splicecache-server" version | head -n 1

# Unit, account and directory definitions.
install -d -m 0755 /etc/sysusers.d /etc/tmpfiles.d
install -m 0644 "$HERE/splicecache.service" "$UNIT_DIR/splicecache.service"
install -m 0644 "$HERE/splicecache.sysusers.conf" /etc/sysusers.d/splicecache.conf
install -m 0644 "$HERE/splicecache.tmpfiles.conf" /etc/tmpfiles.d/splicecache.conf
echo "installed $UNIT_DIR/splicecache.service"

# Account.
if ! id "$SVC_USER" >/dev/null 2>&1; then
	if command -v systemd-sysusers >/dev/null 2>&1; then
		systemd-sysusers /etc/sysusers.d/splicecache.conf
	else
		useradd --system --user-group --home-dir /var/lib/splicecache --no-create-home \
			--shell /usr/sbin/nologin "$SVC_USER"
	fi
	echo "created the system account $SVC_USER"
fi

# Directories.
if command -v systemd-tmpfiles >/dev/null 2>&1; then
	systemd-tmpfiles --create /etc/tmpfiles.d/splicecache.conf
else
	install -d -m 0750 -o root -g "$SVC_USER" "$ETC" "$ETC/secrets"
	install -d -m 0750 -o "$SVC_USER" -g "$SVC_USER" /var/lib/splicecache /var/log/splicecache
fi
fix_permissions

systemctl daemon-reload
if [ "$enable" -eq 1 ]; then
	systemctl enable splicecache.service
fi

config=$ETC/splicecache.yaml
echo
if [ -f "$config" ]; then
	cat <<EOF
The existing configuration $config was kept as it is.

Next steps:
  1. Check it against this version:
       splicecache-server check --config $config --profile local
  2. Start or restart the service:
       systemctl restart splicecache
       systemctl status splicecache
       journalctl -u splicecache -n 50
EOF
else
	cat <<EOF
No configuration exists yet; the service will not start without one.

Next steps:
  1. Create a configuration and fresh secrets (existing files are kept):
       splicecache-server init --profile standard --layout host --dir $ETC
     The standard profile keeps results in a store server (an external
     key-value server that speaks RESP2), expected at 127.0.0.1:6379. Either
     start your store server with the generated $ETC/store.conf, or put the
     URL of one that already runs into $ETC/secrets/store_url.
  2. Let the service account read the new files:
       $0 --fix-permissions
  3. Check the configuration:
       splicecache-server check --config $config --profile local
  4. Review the resource limits in the unit (MemoryMax, CPUQuota, ...):
       systemctl edit splicecache
  5. Start the service and verify it:
       systemctl start splicecache
       systemctl status splicecache
       splicecache-cli --credentials-file $ETC/secrets/admin_token doctor --strict
EOF
fi
