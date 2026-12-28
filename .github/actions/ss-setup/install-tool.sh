#!/usr/bin/env bash
# Installs the scanners the ss-* workflows run, each at one pinned version.
#
#   bash install-tool.sh gitleaks            # one tool
#   bash install-tool.sh semgrep trivy       # several
#
# This file is the only place a scanner's version is written. A workflow
# asks for a tool by name (`with: tools: gitleaks` on the ss-setup step), so
# the version a check runs with changes in a commit to this file and nowhere
# else: in the slopstopper repo by a pull request, in an adopter's repo by
# the refresh that brings the new file in.
#
# A release archive is checked against the SHA-256 written here before
# anything in it is run, so an asset replaced upstream after the pin fails
# the job rather than running in it. To move a tool, change its version and
# every checksum under it together; the checksums are in the
# `<tool>_<version>_checksums.txt` file of the tool's GitHub release.
#
# Semgrep comes from PyPI at an exact version. Its own dependencies are
# resolved by pip at install time and are not pinned here.
#
# Exit codes follow the checks': 0 installed, 1 a download failed its
# checksum, 2 the tool or the platform is not one this file knows.

set -euo pipefail

GITLEAKS_VERSION="8.30.1"
TRIVY_VERSION="0.77.0"
SEMGREP_VERSION="1.190.0"

# SHA-256 of each release archive, keyed "<tool>-<os>-<arch>".
checksum_for() {
	case "$1" in
		gitleaks-linux-x64)    echo "551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb" ;;
		gitleaks-linux-arm64)  echo "e4a487ee7ccd7d3a7f7ec08657610aa3606637dab924210b3aee62570fb4b080" ;;
		gitleaks-darwin-x64)   echo "dfe101a4db2255fc85120ac7f3d25e4342c3c20cf749f2c20a18081af1952709" ;;
		gitleaks-darwin-arm64) echo "b40ab0ae55c505963e365f271a8d3846efbc170aa17f2607f13df610a9aeb6a5" ;;
		trivy-linux-x64)       echo "c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6" ;;
		trivy-linux-arm64)     echo "fd74c0251b136a68532f1cdbe38c3a52c2da1b4f11b0b81f643babfbc36ca595" ;;
		trivy-darwin-x64)      echo "80418b41b3371b2013a28d438f6051e0d430ba6619a71efb4bcb423b367fdfd7" ;;
		trivy-darwin-arm64)    echo "83a0ed9b360e31c07b9bdfed3dadea01136f83fbe3b7f6f57112b2aa033783c5" ;;
		*) return 1 ;;
	esac
}

# The release archive's URL for a tool on this platform.
url_for() {
	local tool="$1" os="$2" arch="$3"
	case "$tool" in
		gitleaks)
			echo "https://github.com/gitleaks/gitleaks/releases/download/v${GITLEAKS_VERSION}/gitleaks_${GITLEAKS_VERSION}_${os}_${arch}.tar.gz"
			;;
		trivy)
			local trivy_os="Linux" trivy_arch="64bit"
			[ "$os" = "darwin" ] && trivy_os="macOS"
			[ "$arch" = "arm64" ] && trivy_arch="ARM64"
			echo "https://github.com/aquasecurity/trivy/releases/download/v${TRIVY_VERSION}/trivy_${TRIVY_VERSION}_${trivy_os}-${trivy_arch}.tar.gz"
			;;
	esac
}

could_not_run() {
	echo "::error::install-tool.sh: $1" >&2
	exit 2
}

platform_os() {
	case "$(uname -s)" in
		Linux) echo "linux" ;;
		Darwin) echo "darwin" ;;
		*) return 1 ;;
	esac
}

platform_arch() {
	case "$(uname -m)" in
		x86_64 | amd64) echo "x64" ;;
		aarch64 | arm64) echo "arm64" ;;
		*) return 1 ;;
	esac
}

sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	else
		shasum -a 256 "$1" | cut -d' ' -f1
	fi
}

# Where the binaries go: a directory of this job's own, put on PATH for the
# steps that follow. Nothing is written to a system directory, so a
# self-hosted runner needs no sudo.
tools_bin() {
	echo "${SLOPSTOPPER_TOOLS_DIR:-${RUNNER_TEMP:-${TMPDIR:-/tmp}}/slopstopper-tools}/bin"
}

install_release_binary() {
	local tool="$1" os arch want url bin archive got
	os="$(platform_os)" || could_not_run "no pinned ${tool} build for $(uname -s). Install ${tool} on the runner and drop it from the step's tools."
	arch="$(platform_arch)" || could_not_run "no pinned ${tool} build for $(uname -m). Install ${tool} on the runner and drop it from the step's tools."
	want="$(checksum_for "${tool}-${os}-${arch}")" || could_not_run "no checksum recorded for ${tool} on ${os}-${arch}."
	url="$(url_for "$tool" "$os" "$arch")"
	bin="$(tools_bin)"
	mkdir -p "$bin"
	archive="$(mktemp)"
	curl -sSfL --retry 3 --retry-delay 2 -o "$archive" "$url"
	got="$(sha256_of "$archive")"
	if [ "$got" != "$want" ]; then
		rm -f "$archive"
		echo "::error::install-tool.sh: ${url} does not match its pinned SHA-256 (expected ${want}, got ${got}). Nothing was installed." >&2
		exit 1
	fi
	tar -xzf "$archive" -C "$bin" "$tool"
	rm -f "$archive"
	chmod +x "${bin}/${tool}"
	export PATH="${bin}:${PATH}"
	if [ -n "${GITHUB_PATH:-}" ]; then
		echo "$bin" >> "$GITHUB_PATH"
	fi
}

install_tool() {
	case "$1" in
		gitleaks)
			install_release_binary gitleaks
			echo "gitleaks $(gitleaks version)"
			;;
		trivy)
			install_release_binary trivy
			trivy --version | head -n 1
			;;
		semgrep)
			pip install --quiet --disable-pip-version-check "semgrep==${SEMGREP_VERSION}"
			echo "semgrep $(semgrep --version)"
			;;
		*)
			could_not_run "unknown tool '$1'. This file installs: gitleaks, semgrep, trivy."
			;;
	esac
}

[ "$#" -gt 0 ] || could_not_run "name at least one tool: gitleaks, semgrep, trivy."

for tool in "$@"; do
	install_tool "$tool"
done
