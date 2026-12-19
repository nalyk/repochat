#!/bin/sh
# Installs repochat for the current user. No root, no changes to shell files.
#
#   curl -fsSL https://raw.githubusercontent.com/nalyk/repochat/main/install.sh | sh
#
# REPOCHAT_VERSION      a release tag such as v1.2.3 (default: the latest release)
# REPOCHAT_INSTALL_DIR  where the binary goes (default: ~/.local/bin)
#
# It downloads the release archive for this machine and checks it against the
# release's SHA256SUMS.txt. While no release exists it builds the latest source
# with Go instead, and says so. It never falls back after a failed download or
# a checksum mismatch.
set -eu

repo=https://github.com/nalyk/repochat
module=github.com/nalyk/repochat

say() { printf '%s\n' "$*"; }
die() {
	printf 'install: %s\n' "$*" >&2
	exit 1
}
have() { command -v "$1" >/dev/null 2>&1; }

fetch() { # url file
	curl --proto '=https' --tlsv1.2 -fsSL --retry 3 --connect-timeout 20 -o "$2" "$1"
}

sha256() { # file
	if have sha256sum; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif have shasum; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	else
		die "neither sha256sum nor shasum is available, so the download cannot be checked"
	fi
}

# latest_tag prints the latest release's tag, or nothing when there is no
# release. GitHub redirects releases/latest to releases/tag/<tag>, and to the
# plain list when there is none.
latest_tag() {
	url=$(curl --proto '=https' --tlsv1.2 -fsSLI --retry 3 --connect-timeout 20 \
		-o /dev/null -w '%{url_effective}' "$repo/releases/latest") ||
		die "cannot reach $repo"
	case $url in
	*/releases/tag/*) printf '%s\n' "${url##*/releases/tag/}" ;;
	*/releases) ;;
	*) die "unexpected answer from GitHub: $url" ;;
	esac
}

from_release() { # tag
	case $1 in
	v[0-9]*) ;;
	*) die "not a release tag: $1 (expected something like v1.2.3)" ;;
	esac
	case $1 in
	*[!A-Za-z0-9._-]*) die "not a release tag: $1" ;;
	esac
	name=repochat-$1-$os-$arch
	say "Downloading $name from $repo/releases/tag/$1"
	fetch "$repo/releases/download/$1/SHA256SUMS.txt" "$tmp/sums" ||
		die "cannot download the checksums of $1; nothing was installed"
	fetch "$repo/releases/download/$1/$name.tar.gz" "$tmp/archive" ||
		die "cannot download $name.tar.gz; nothing was installed"
	want=$(awk -v f="$name.tar.gz" '$2 == f || $2 == "*" f { print $1 }' "$tmp/sums")
	[ -n "$want" ] || die "SHA256SUMS.txt does not list $name.tar.gz; nothing was installed"
	got=$(sha256 "$tmp/archive")
	[ "$got" = "$want" ] ||
		die "checksum mismatch for $name.tar.gz (expected $want, got $got); nothing was installed"
	say "Checksum verified."
	tar -xzf "$tmp/archive" -C "$tmp" "$name/repochat" ||
		die "the archive does not hold $name/repochat; nothing was installed"
	built=$tmp/$name/repochat
}

from_source() {
	say "repochat has no published release yet."
	have go || die "building from source needs Go 1.25 or newer: install it from https://go.dev/dl/ and run this again"
	say "Building the latest source with $(go version | cut -d ' ' -f 3): go install $module@latest"
	# GOBIN and cross-compilation settings of the user's shell must not decide
	# where the binary lands or what it runs on.
	env -u GOOS -u GOARCH GOBIN="$tmp/bin" CGO_ENABLED=0 go install "$module@latest" ||
		die "the build failed; nothing was installed"
	built=$tmp/bin/repochat
}

main() {
	have curl || die "curl is required"
	case $(uname -s) in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) die "repochat runs on Linux and macOS, not on $(uname -s)" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "there is no build for $(uname -m)" ;;
	esac
	dir=${REPOCHAT_INSTALL_DIR:-${HOME:?HOME is not set}/.local/bin}

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM

	tag=${REPOCHAT_VERSION:-}
	[ -n "$tag" ] || tag=$(latest_tag)
	if [ -n "$tag" ]; then
		from_release "$tag"
	else
		from_source
	fi

	"$built" version || die "the new binary does not run on this machine; nothing was installed"
	# repochat replaces an older copy atomically and says whether the
	# directory is on PATH.
	"$built" install --dir "$dir"
	have git || say "repochat also needs git 2.25 or newer, which was not found."
}

# Last line on purpose: a download cut short defines functions and runs nothing.
main "$@"
