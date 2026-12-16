#!/bin/sh
# Set or verify the release version.
#
#   scripts/set-version.sh X.Y.Z     set a new release version
#   scripts/set-version.sh --check   verify that every place agrees (used by CI)
#
# The VERSION file is the single source. Setting a version also updates, when
# the files exist:
#
#   deploy/helm/splicecache/Chart.yaml   "version" and "appVersion"
#   deploy/kubernetes/base/kustomization.yaml   image tag and version label
#   CHANGELOG.md                         a dated "## [X.Y.Z]" heading is put
#                                        directly under "## [Unreleased]", so
#                                        the unreleased notes become the notes
#                                        of the new release
#
# Versions follow Semantic Versioning 2.0.0. Build metadata ("+...") is not
# accepted because the version is also used in image tags and file names.
set -eu

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

CHART=deploy/helm/splicecache/Chart.yaml
KUSTOM=deploy/kubernetes/base/kustomization.yaml
CHANGELOG=CHANGELOG.md

usage() {
	sed -n '2,16p' "$0" | sed 's/^# \{0,1\}//'
}

die() {
	echo "set-version.sh: $*" >&2
	exit 1
}

is_semver() {
	num='(0|[1-9][0-9]*)'
	pre='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
	printf '%s\n' "$1" | grep -Eq "^$num\.$num\.$num(-$pre(\.$pre)*)?\$"
}

# chart_field KEY: value of a top-level key in Chart.yaml, without quotes.
chart_field() {
	sed -n "s/^$1:[[:space:]]*//p" "$CHART" | head -n 1 |
		sed -e 's/[[:space:]]*#.*$//' -e 's/[[:space:]]*$//' -e 's/^"\(.*\)"$/\1/' -e "s/^'\(.*\)'\$/\1/"
}

# First release heading in the changelog, for example "## [0.1.0] - 2026-01-31".
changelog_top() {
	sed -n 's/^## \[\([0-9][^]]*\)\].*$/\1/p' "$CHANGELOG" | head -n 1
}

check() {
	status=0
	[ -f VERSION ] || die "the VERSION file is missing"
	v=$(tr -d ' \t\r\n' <VERSION)
	if is_semver "$v"; then
		echo "ok    VERSION                               $v"
	else
		echo "FAIL  VERSION                               \"$v\" is not a valid version (expected X.Y.Z or X.Y.Z-pre)"
		status=1
	fi

	if [ -f "$CHART" ]; then
		for key in version appVersion; do
			got=$(chart_field "$key")
			if [ "$got" = "$v" ]; then
				echo "ok    $CHART ($key)"
			else
				echo "FAIL  $CHART ($key) is \"$got\", expected \"$v\""
				status=1
			fi
		done
	else
		echo "skip  $CHART (not present)"
	fi

	# The plain manifests carry the version as the image tag and as a label.
	if [ -f "$KUSTOM" ]; then
		stale=$(grep -E 'newTag:|app\.kubernetes\.io/version:' "$KUSTOM" | grep -vc "\"$v\"" || true)
		if [ "$stale" -eq 0 ]; then
			echo "ok    $KUSTOM (image tag and version label)"
		else
			echo "FAIL  $KUSTOM has $stale version field(s) that are not \"$v\""
			status=1
		fi
	else
		echo "skip  $KUSTOM (not present)"
	fi

	if [ -f "$CHANGELOG" ]; then
		got=$(changelog_top)
		if [ "$got" = "$v" ]; then
			echo "ok    $CHANGELOG (latest release heading)"
		else
			echo "FAIL  $CHANGELOG latest release heading is \"$got\", expected \"$v\""
			status=1
		fi
	else
		echo "skip  $CHANGELOG (not present)"
	fi

	if [ "$status" -ne 0 ]; then
		echo "version check failed; fix with: scripts/set-version.sh $v" >&2
	fi
	return "$status"
}

set_version() {
	new=$1
	is_semver "$new" ||
		die "\"$new\" is not a valid version (expected X.Y.Z or X.Y.Z-pre, without a leading \"v\" or build metadata)"
	today=$(date -u +%Y-%m-%d)

	# Validate everything before the first write, so a failure changes nothing.
	changelog_action=skip
	if [ -f "$CHANGELOG" ]; then
		if grep -q "^## \[$new\]" "$CHANGELOG"; then
			changelog_action=present
		elif grep -q '^## \[Unreleased\]' "$CHANGELOG"; then
			changelog_action=insert
		else
			die "$CHANGELOG has no \"## [Unreleased]\" heading; add one, then run this again"
		fi
	fi
	if [ -f "$CHART" ]; then
		grep -q '^version:' "$CHART" || die "$CHART has no top-level \"version:\" key"
		grep -q '^appVersion:' "$CHART" || die "$CHART has no top-level \"appVersion:\" key"
	fi

	old=""
	[ -f VERSION ] && old=$(tr -d ' \t\r\n' <VERSION)
	printf '%s\n' "$new" >VERSION
	echo "VERSION: ${old:-(none)} -> $new"

	if [ -f "$CHART" ]; then
		tmp=$CHART.tmp.$$
		sed -e "s/^version:.*\$/version: $new/" -e "s/^appVersion:.*\$/appVersion: \"$new\"/" "$CHART" >"$tmp"
		mv "$tmp" "$CHART"
		echo "$CHART: version and appVersion -> $new"
	else
		echo "$CHART: not present, skipped"
	fi

	if [ -f "$KUSTOM" ]; then
		tmp=$KUSTOM.tmp.$$
		sed -e "s/^\([[:space:]]*newTag:\).*\$/\1 \"$new\"/" \
			-e "s/^\([[:space:]]*app\.kubernetes\.io\/version:\).*\$/\1 \"$new\"/" "$KUSTOM" >"$tmp"
		mv "$tmp" "$KUSTOM"
		echo "$KUSTOM: image tag and version label -> $new"
	else
		echo "$KUSTOM: not present, skipped"
	fi

	case $changelog_action in
	insert)
		tmp=$CHANGELOG.tmp.$$
		awk -v heading="## [$new] - $today" '
			{ print }
			!done && /^## \[Unreleased\]/ { print ""; print heading; done = 1 }
		' "$CHANGELOG" >"$tmp"
		mv "$tmp" "$CHANGELOG"
		echo "$CHANGELOG: added \"## [$new] - $today\" under \"## [Unreleased]\""
		;;
	present)
		echo "$CHANGELOG: already has a \"## [$new]\" heading, left unchanged"
		;;
	skip)
		echo "$CHANGELOG: not present, skipped"
		;;
	esac

	echo "next: review the diff, commit, then tag v$new"
}

if [ $# -eq 0 ]; then
	usage >&2
	exit 2
fi
case $1 in
-h | --help)
	usage
	;;
--check)
	[ $# -eq 1 ] || die "--check takes no further arguments"
	check
	;;
-*)
	die "unknown option: $1 (try --help)"
	;;
*)
	[ $# -eq 1 ] || die "expected exactly one version"
	set_version "$1"
	;;
esac
