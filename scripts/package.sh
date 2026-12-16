#!/bin/sh
# Package the binaries built by scripts/build.sh into release archives.
#
#   scripts/package.sh [--dist DIR]
#
# Reads   DIR/<os>-<arch>/            (default DIR: dist)
# Writes  DIR/release/splicecache-<version>-<os>-<arch>.tar.gz   (linux, darwin)
#         DIR/release/splicecache-<version>-<os>-<arch>.zip      (windows)
#         DIR/release/splicecache-<version>.spdx.json            (SPDX 2.3 SBOM)
#         DIR/release/BUILD-INFO.txt
#         DIR/release/SHA256SUMS
#
# Each archive holds both binaries, the documents that exist at the repository
# root (LICENSE, NOTICE, README.md, README.ko.md, CHANGELOG.md) and the
# host-service files for its operating system.
set -eu

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

GO=${GO:-go}
DOCS="LICENSE NOTICE README.md README.ko.md CHANGELOG.md"

usage() {
	sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//'
}

die() {
	echo "package.sh: $*" >&2
	exit 1
}

warn() {
	echo "package.sh: warning: $*" >&2
}

dist=dist
while [ $# -gt 0 ]; do
	case $1 in
	--dist)
		[ $# -ge 2 ] || die "--dist needs a directory"
		dist=$2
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

[ -d "$dist" ] || die "$dist/ does not exist; run scripts/build.sh --all first"
[ -f VERSION ] || die "the VERSION file is missing"
version=$(tr -d ' \t\r\n' <VERSION)

# --- tools -----------------------------------------------------------------

if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | cut -d ' ' -f 1; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
else
	die "neither sha256sum nor shasum was found"
fi

if command -v zip >/dev/null 2>&1; then
	ziptool=zip
elif command -v python3 >/dev/null 2>&1; then
	ziptool=python3
else
	ziptool=""
fi

# GNU tar can write archives that do not depend on the packaging user or on
# file order; other tar implementations get a plain archive.
if tar --version 2>/dev/null | grep -q 'GNU tar'; then
	gnutar=1
else
	gnutar=0
fi

meta() { # meta FILE KEY
	sed -n "s/^$2=//p" "$1" | head -n 1
}

# --- collect targets ---------------------------------------------------------

targets=""
commit=""
build_date=""
go_version=""
for metafile in "$dist"/*-*/build-meta.env; do
	[ -f "$metafile" ] || continue
	dir=$(dirname "$metafile")
	name=$(basename "$dir")
	v=$(meta "$metafile" version)
	c=$(meta "$metafile" commit)
	[ "$v" = "$version" ] ||
		die "$dir was built as version $v but VERSION says $version; rebuild with scripts/build.sh --all"
	if [ -z "$targets" ]; then
		commit=$c
		build_date=$(meta "$metafile" build_date)
		go_version=$(meta "$metafile" go_version)
	else
		[ "$c" = "$commit" ] ||
			die "$dir was built from commit $c, others from $commit; rebuild with scripts/build.sh --all"
		[ "$(meta "$metafile" go_version)" = "$go_version" ] ||
			die "$dir was built with another Go version; rebuild with scripts/build.sh --all"
	fi
	targets="$targets $name"
done
[ -n "$targets" ] || die "no builds found under $dist/; run scripts/build.sh --all first"

# The SBOM states that the Go standard library is the only dependency.
# Refuse to write that statement if the module graph says otherwise.
if command -v "$GO" >/dev/null 2>&1; then
	modules=$("$GO" list -m all | wc -l | tr -d ' ')
	[ "$modules" = 1 ] ||
		die "the module graph lists $modules modules; the SBOM generator only covers a dependency-free build"
else
	warn "the Go toolchain was not found; the module graph was not re-checked"
fi
if grep -Eq '^[[:space:]]*require([[:space:]]|\()' go.mod; then
	die "go.mod has require directives; the SBOM generator only covers a dependency-free build"
fi

release=$dist/release
rm -rf "$release"
mkdir -p "$release"
stage=$(mktemp -d "${TMPDIR:-/tmp}/splicecache-package.XXXXXX")
trap 'rm -rf "$stage"' EXIT HUP INT TERM

# --- archives ----------------------------------------------------------------

# Documents that do not exist yet are left out, with one warning each.
docs=""
for f in $DOCS; do
	if [ -f "$f" ]; then
		docs="$docs $f"
	else
		warn "$f does not exist yet; it is left out of the archives"
	fi
done

archives=""
for name in $targets; do
	os=${name%-*}
	arch=${name#*-}
	base=splicecache-$version-$os-$arch
	pkg=$stage/$base
	mkdir -p "$pkg"
	chmod 0755 "$pkg"

	ext=""
	[ "$os" = windows ] && ext=.exe
	for c in splicecache-server splicecache-cli; do
		[ -f "$dist/$name/$c$ext" ] || die "$dist/$name/$c$ext is missing; rebuild with scripts/build.sh"
		cp "$dist/$name/$c$ext" "$pkg/$c$ext"
		chmod 0755 "$pkg/$c$ext"
	done

	for f in $docs; do
		cp "$f" "$pkg/$f"
		chmod 0644 "$pkg/$f"
	done

	case $os in
	linux) svc=systemd ;;
	darwin) svc=launchd ;;
	windows) svc=windows ;;
	*) svc="" ;;
	esac
	if [ -n "$svc" ] && [ -d "deploy/$svc" ]; then
		mkdir -p "$pkg/$svc"
		chmod 0755 "$pkg/$svc"
		for f in "deploy/$svc"/*; do
			[ -f "$f" ] || continue
			cp "$f" "$pkg/$svc/"
			case $f in
			*.sh) chmod 0755 "$pkg/$svc/$(basename "$f")" ;;
			*) chmod 0644 "$pkg/$svc/$(basename "$f")" ;;
			esac
		done
	else
		warn "deploy/$svc does not exist; no host-service files in $base"
	fi

	if [ "$os" = windows ]; then
		archive=$base.zip
		case $ziptool in
		zip) (cd "$stage" && zip -q -r -X "$archive" "$base") ;;
		python3) (cd "$stage" && python3 -m zipfile -c "$archive" "$base" >/dev/null) ;;
		*) die "cannot write $archive: neither zip nor python3 was found" ;;
		esac
		mv "$stage/$archive" "$release/$archive"
	else
		archive=$base.tar.gz
		if [ "$gnutar" = 1 ]; then
			tar -C "$stage" --sort=name --owner=0 --group=0 --numeric-owner -cf - "$base" |
				gzip -n -9 >"$release/$archive"
		else
			tar -C "$stage" -cf - "$base" | gzip -n -9 >"$release/$archive"
		fi
	fi
	archives="$archives $archive"
	echo "wrote $release/$archive"
done

# --- SBOM (SPDX 2.3, JSON) -----------------------------------------------------
#
# Two packages, because that is all there is: SpliceCache itself and the Go
# standard library that is linked into the binaries by the Go toolchain.

created=$(date -u +%Y-%m-%dT%H:%M:%SZ)
go_number=${go_version#go}
sbom=splicecache-$version.spdx.json

if [ "$commit" = unknown ]; then
	download=NOASSERTION
else
	download="git+https://github.com/snclabs/splice-cache.git@$commit"
fi
if [ -f LICENSE ] && grep -q 'Apache License' LICENSE; then
	declared=Apache-2.0
else
	declared=NOASSERTION
	warn "LICENSE is missing or is not the Apache License; the SBOM declares no license for SpliceCache"
fi

cat >"$release/$sbom" <<EOF
{
  "spdxVersion": "SPDX-2.3",
  "dataLicense": "CC0-1.0",
  "SPDXID": "SPDXRef-DOCUMENT",
  "name": "splicecache-$version",
  "documentNamespace": "https://github.com/snclabs/splice-cache/spdx/splicecache-$version-$commit-$(echo "$created" | tr -d ':-')",
  "creationInfo": {
    "created": "$created",
    "creators": [
      "Tool: splicecache-package.sh-$version"
    ],
    "comment": "Written by scripts/package.sh. The binaries are built with CGO_ENABLED=0 from a module without third-party dependencies; the script refuses to write this file when go.mod declares a dependency."
  },
  "documentDescribes": [
    "SPDXRef-Package-splicecache"
  ],
  "packages": [
    {
      "SPDXID": "SPDXRef-Package-splicecache",
      "name": "splicecache",
      "versionInfo": "$version",
      "downloadLocation": "$download",
      "filesAnalyzed": false,
      "licenseConcluded": "NOASSERTION",
      "licenseDeclared": "$declared",
      "copyrightText": "NOASSERTION",
      "primaryPackagePurpose": "APPLICATION",
      "externalRefs": [
        {
          "referenceCategory": "PACKAGE-MANAGER",
          "referenceType": "purl",
          "referenceLocator": "pkg:golang/github.com/snclabs/splice-cache@v$version"
        }
      ]
    },
    {
      "SPDXID": "SPDXRef-Package-go-stdlib",
      "name": "Go standard library and toolchain",
      "versionInfo": "$go_version",
      "downloadLocation": "NOASSERTION",
      "filesAnalyzed": false,
      "licenseConcluded": "NOASSERTION",
      "licenseDeclared": "BSD-3-Clause",
      "copyrightText": "NOASSERTION",
      "primaryPackagePurpose": "LIBRARY",
      "externalRefs": [
        {
          "referenceCategory": "PACKAGE-MANAGER",
          "referenceType": "purl",
          "referenceLocator": "pkg:golang/stdlib@v$go_number"
        }
      ]
    }
  ],
  "relationships": [
    {
      "spdxElementId": "SPDXRef-DOCUMENT",
      "relationshipType": "DESCRIBES",
      "relatedSpdxElement": "SPDXRef-Package-splicecache"
    },
    {
      "spdxElementId": "SPDXRef-Package-splicecache",
      "relationshipType": "DEPENDS_ON",
      "relatedSpdxElement": "SPDXRef-Package-go-stdlib"
    },
    {
      "spdxElementId": "SPDXRef-Package-go-stdlib",
      "relationshipType": "BUILD_TOOL_OF",
      "relatedSpdxElement": "SPDXRef-Package-splicecache"
    }
  ]
}
EOF
echo "wrote $release/$sbom"

# --- BUILD-INFO.txt and SHA256SUMS ----------------------------------------------

{
	echo "SpliceCache build information"
	echo
	echo "version:     $version"
	echo "commit:      $commit"
	echo "build date:  $build_date"
	echo "packaged:    $created"
	echo "go:          $go_version"
	echo "cgo:         disabled (CGO_ENABLED=0)"
	echo "targets:    $(echo "$targets" | tr '-' '/')"
	echo
	echo "SHA-256 checksums:"
	for a in $archives $sbom; do
		echo "$(sha256 "$release/$a")  $a"
	done
} >"$release/BUILD-INFO.txt"
echo "wrote $release/BUILD-INFO.txt"

: >"$release/SHA256SUMS"
for a in $archives $sbom BUILD-INFO.txt; do
	echo "$(sha256 "$release/$a")  $a" >>"$release/SHA256SUMS"
done
echo "wrote $release/SHA256SUMS"
echo "verify with: (cd $release && sha256sum -c SHA256SUMS)"
