#!/bin/sh
# Build splicecache-server and splicecache-cli.
#
#   scripts/build.sh                    build for the host into dist/<os>-<arch>/
#   scripts/build.sh --all              build the six supported targets
#   scripts/build.sh --target linux/arm64 [--target ...]
#   scripts/build.sh --out DIR          use DIR instead of dist/
#
# Whenever the target of this machine is built, its two binaries are also
# copied to dist/host/.
#
# The binaries are built with CGO_ENABLED=0 (statically linked on Linux) and
# carry the release version, the commit and the build date. These can be
# overridden from the environment:
#
#   VERSION      default: contents of the VERSION file
#   COMMIT       default: git rev-parse --short HEAD, or "unknown"
#   BUILD_DATE   default: now in UTC (or SOURCE_DATE_EPOCH when it is set)
#   GO           default: go
set -eu

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

GO=${GO:-go}
MODULE=github.com/snclabs/splice-cache
ALL_TARGETS="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"
COMMANDS="splicecache-server splicecache-cli"

usage() {
	sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'
}

die() {
	echo "build.sh: $*" >&2
	exit 1
}

out=dist
targets=""
while [ $# -gt 0 ]; do
	case $1 in
	--all)
		targets=$ALL_TARGETS
		;;
	--target)
		[ $# -ge 2 ] || die "--target needs a value such as linux/arm64"
		targets="$targets $2"
		shift
		;;
	--out)
		[ $# -ge 2 ] || die "--out needs a directory"
		out=$2
		shift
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

command -v "$GO" >/dev/null 2>&1 || die "the Go toolchain was not found (looked for: $GO)"

host="$("$GO" env GOOS)/$("$GO" env GOARCH)"
if [ -z "$targets" ]; then
	targets=$host
fi

for t in $targets; do
	case " $ALL_TARGETS " in
	*" $t "*) ;;
	*) die "unsupported target: $t (supported: $ALL_TARGETS)" ;;
	esac
done

# Release version.
if [ -z "${VERSION:-}" ]; then
	[ -f VERSION ] || die "the VERSION file is missing"
	VERSION=$(tr -d ' \t\r\n' <VERSION)
fi
[ -n "$VERSION" ] || die "the version is empty"

# Commit: "unknown" outside a git checkout or before the first commit.
if [ -z "${COMMIT:-}" ]; then
	COMMIT=$(git rev-parse --short HEAD 2>/dev/null) || COMMIT=unknown
	[ -n "$COMMIT" ] || COMMIT=unknown
fi

# Build date in UTC. SOURCE_DATE_EPOCH gives a repeatable value.
if [ -z "${BUILD_DATE:-}" ]; then
	fmt=+%Y-%m-%dT%H:%M:%SZ
	if [ -n "${SOURCE_DATE_EPOCH:-}" ]; then
		BUILD_DATE=$(date -u -d "@$SOURCE_DATE_EPOCH" "$fmt" 2>/dev/null) ||
			BUILD_DATE=$(date -u -r "$SOURCE_DATE_EPOCH" "$fmt" 2>/dev/null) ||
			die "cannot format SOURCE_DATE_EPOCH=$SOURCE_DATE_EPOCH"
	else
		BUILD_DATE=$(date -u "$fmt")
	fi
fi

GO_VERSION=$("$GO" env GOVERSION)
LDFLAGS="-s -w -X $MODULE/internal/version.Release=$VERSION -X $MODULE/internal/version.Commit=$COMMIT -X $MODULE/internal/version.BuildDate=$BUILD_DATE"

echo "version $VERSION, commit $COMMIT, built $BUILD_DATE, $GO_VERSION"

for t in $targets; do
	os=${t%/*}
	arch=${t#*/}
	dir=$out/$os-$arch
	ext=""
	[ "$os" = windows ] && ext=.exe
	mkdir -p "$dir"
	for c in $COMMANDS; do
		CGO_ENABLED=0 GOOS=$os GOARCH=$arch "$GO" build \
			-trimpath -buildvcs=false -ldflags "$LDFLAGS" \
			-o "$dir/$c$ext" "./cmd/$c"
	done
	# Read by package.sh; not shipped in the archives.
	{
		echo "version=$VERSION"
		echo "commit=$COMMIT"
		echo "build_date=$BUILD_DATE"
		echo "go_version=$GO_VERSION"
		echo "target=$os/$arch"
	} >"$dir/build-meta.env"
	echo "built $dir/"
	# The build for this machine is also available under a fixed name, so
	# other scripts do not have to work out <os>-<arch>.
	if [ "$t" = "$host" ]; then
		mkdir -p "$out/host"
		for c in $COMMANDS; do
			# Copy, then rename: a binary that is running cannot be
			# written to, but it can be replaced.
			cp "$dir/$c$ext" "$out/host/$c$ext.new"
			mv -f "$out/host/$c$ext.new" "$out/host/$c$ext"
		done
		echo "copied to $out/host/"
	fi
done
