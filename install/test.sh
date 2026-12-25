#!/bin/sh
# AC-40: runs install.sh as a non-root user against a fake release server (internal/tools/fakerelease) that serves
# archives of a stand-in ember script, and checks what it installs, prints and refuses.
#
# Usage: install/test.sh, from anywhere. Needs Go, curl and tar. Stops at the first failing case.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
repo=$(dirname "$here")
work=$(mktemp -d "${TMPDIR:-/tmp}/ember-install-test.XXXXXX")
server=
cleanup() {
	if [ -n "$server" ]; then kill "$server" 2>/dev/null || true; fi
	chmod -R u+w "$work" 2>/dev/null || true
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# install.sh finds curl, tar, awk, mktemp, uname and sysctl here on macOS and Linux.
base_path=/usr/bin:/bin:/usr/sbin:/sbin
case_name=

fail() {
	printf 'FAIL %s: %s\n' "$case_name" "$*" >&2
	if [ -f "$work/out" ]; then sed 's/^/    | /' "$work/out" >&2; fi
	exit 1
}

if [ "$(id -u)" -eq 0 ]; then
	echo "run install/test.sh as a non-root user: install.sh must not need root" >&2
	exit 2
fi

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'; else shasum -a 256 "$1" | awk '{print $1}'; fi
}

# The stand-in binary logs every call to $HOME/ember-calls; `setup --dry-run` exits with $4.
fake_ember() {
	cat <<SCRIPT
#!/bin/sh
echo "\$*" >>"\$HOME/ember-calls"
case "\$*" in
version) echo "ember $1 (test, unknown) otelcol 0.0.0 $2/$3" ;;
"setup --dry-run") echo "dry run: no changes"; exit $4 ;;
*) echo "unexpected arguments: \$*" >&2; exit 64 ;;
esac
SCRIPT
}

# release VERSION [DRY_RUN_EXIT]: archives for the four macOS and Linux targets and their checksums.txt.
release() {
	dir="$work/releases/$1"
	mkdir -p "$dir"
	for target in darwin_amd64 darwin_arm64 linux_amd64 linux_arm64; do
		stage="$work/stage/$1/$target"
		mkdir -p "$stage/bin" "$stage/share/ember"
		fake_ember "$1" "${target%_*}" "${target#*_}" "${2:-0}" >"$stage/bin/ember"
		chmod 755 "$stage/bin/ember"
		echo "receivers: {}" >"$stage/share/ember/collector.yaml"
		name="ember_$1_$target.tar.gz"
		tar -czf "$dir/$name" -C "$stage" bin share
		printf '%s  %s\n' "$(sha256 "$dir/$name")" "$name" >>"$dir/checksums.txt"
	done
}

# platform DIR KERNEL MACHINE [TRANSLATED]: stand-ins for uname and sysctl in DIR, which goes first on PATH.
platform() {
	mkdir -p "$1"
	cat >"$1/uname" <<SCRIPT
#!/bin/sh
case "\$1" in -s) echo $2 ;; -m) echo $3 ;; *) exit 1 ;; esac
SCRIPT
	printf '#!/bin/sh\necho %s\n' "${4:-0}" >"$1/sysctl"
	chmod 755 "$1/uname" "$1/sysctl"
}

# start NAME: a new case with an empty HOME.
start() {
	case_name=$1
	home="$work/home/$1"
	mkdir -p "$home"
}

# run [VAR=VALUE ...]: install.sh with only these variables, HOME, PATH and the fake server; sets status.
run() {
	if env -i HOME="$home" PATH="$base_path" TMPDIR="$work" EMBER_RELEASES_URL="$url" "$@" \
		sh "$here/install.sh" >"$work/out" 2>&1; then
		status=0
	else
		status=$?
	fi
}

succeeds() { [ "$status" -eq 0 ] || fail "exit $status, want 0"; }
fails() { [ "$status" -ne 0 ] || fail "exit 0, want an error"; }
prints() { grep -qF -- "$1" "$work/out" || fail "output lacks: $1"; }
omits() { ! grep -qF -- "$1" "$work/out" || fail "output has: $1"; }
# installed FILE VERSION PLATFORM: FILE is the stand-in of that release and platform.
installed() {
	[ -x "$1" ] || fail "$1 is not an executable file"
	# Another HOME, so this call is not logged as one of install.sh's.
	got=$(HOME="$work" "$1" version)
	[ "$got" = "ember $2 (test, unknown) otelcol 0.0.0 $3" ] || fail "$1 version: $got, want $2 for $3"
}
calls() {
	got=$(cat "$home/ember-calls" 2>/dev/null || true)
	[ "$got" = "$1" ] || fail "ember was called with [$got], want [$1]"
}

release 1.2.3
release 1.2.4-rc.1
release 1.3.0 2
release 1.2.5
for archive in "$work/releases/1.2.5"/*.tar.gz; do echo tampered >>"$archive"; done
release 1.2.6
: >"$work/releases/1.2.6/checksums.txt"
# 1.2.7's archives have no bin/ember; 1.2.8's checksums.txt lists archives the server does not have.
release 1.2.7
: >"$work/releases/1.2.7/checksums.txt"
for archive in "$work/releases/1.2.7"/*.tar.gz; do
	target=${archive##*_1.2.7_}
	tar -czf "$archive" -C "$work/stage/1.2.7/${target%.tar.gz}" share
	printf '%s  %s\n' "$(sha256 "$archive")" "${archive##*/}" >>"$work/releases/1.2.7/checksums.txt"
done
release 1.2.8
rm "$work/releases/1.2.8"/*.tar.gz
echo 1.2.3 >"$work/releases/latest"

(cd "$repo" && go build -o "$work/fakerelease" ./internal/tools/fakerelease)
"$work/fakerelease" -dir "$work/releases" -url-file "$work/url" -lifetime 5m &
server=$!
tries=0
while [ ! -s "$work/url" ]; do
	tries=$((tries + 1))
	[ "$tries" -le 100 ] || fail "the fake release server did not start"
	sleep 0.1
done
url=$(cat "$work/url")

host=$work/platform/host
case $(uname -s) in Darwin) platform "$host" Darwin arm64 ;; *) platform "$host" Linux x86_64 ;; esac
# install.sh must never call sudo; this one records that it did.
printf '#!/bin/sh\necho "$*" >>"%s/sudo-calls"\nexit 1\n' "$work" >"$host/sudo"
chmod 755 "$host/sudo"

start latest-default-dir
run PATH="$host:$base_path"
succeeds
case $(uname -s) in Darwin) want=darwin/arm64 ;; *) want=linux/amd64 ;; esac
installed "$home/.local/bin/ember" 1.2.3 "$want"
prints "Downloading ember 1.2.3 for $want"
prints "export PATH=\"$home/.local/bin:\$PATH\""
prints "dry run: no changes"
prints "Next: run '$home/.local/bin/ember setup'"
calls "version
setup --dry-run"
[ -z "$(find "$home/.local/bin" -name '.ember.install.*')" ] || fail "left a temporary file in $home/.local/bin"
echo "ok   latest release into ~/.local/bin, PATH line, setup --dry-run only"

start pinned-dir-on-path
run PATH="$home/tools:$host:$base_path" EMBER_VERSION=v1.2.4-rc.1 EMBER_INSTALL_DIR="$home/tools"
succeeds
installed "$home/tools/ember" 1.2.4-rc.1 "$want"
omits "export PATH"
prints "Next: run 'ember setup'"
echo "ok   EMBER_VERSION and EMBER_INSTALL_DIR on PATH, no PATH line"

run PATH="$host:$base_path" EMBER_INSTALL_DIR="$home/tools"
succeeds
installed "$home/tools/ember" 1.2.3 "$want"
echo "ok   upgrade replaces the installed binary"

rm "$home/ember-calls"
run PATH="$host:$base_path" EMBER_VERSION=1.2.5 EMBER_INSTALL_DIR="$home/tools"
fails
prints "checksum mismatch for ember_1.2.5_"
prints "nothing was installed"
installed "$home/tools/ember" 1.2.3 "$want"
calls ""
start checksum-mismatch-fresh
run PATH="$host:$base_path" EMBER_VERSION=1.2.5
fails
prints "checksum mismatch"
[ ! -e "$home/.local/bin" ] || fail "created $home/.local/bin"
calls ""
echo "ok   checksum mismatch exits non-zero and installs nothing"

start not-in-checksums
run PATH="$host:$base_path" EMBER_VERSION=1.2.6
fails
prints "checksums.txt of release 1.2.6 does not list"
[ ! -e "$home/.local/bin" ] || fail "created $home/.local/bin"
echo "ok   an archive missing from checksums.txt installs nothing"

start archive-without-binary
run PATH="$host:$base_path" EMBER_VERSION=1.2.7
fails
prints "has no bin/ember; nothing was installed"
[ ! -e "$home/.local/bin/ember" ] || fail "installed $home/.local/bin/ember"
echo "ok   an archive without bin/ember installs nothing"

start missing-archive
run PATH="$host:$base_path" EMBER_VERSION=1.2.8
fails
prints "cannot download ember_1.2.8_"
[ ! -e "$home/.local/bin" ] || fail "created $home/.local/bin"
echo "ok   a missing archive installs nothing"

start missing-release
run PATH="$host:$base_path" EMBER_VERSION=9.9.9
fails
prints "cannot download checksums.txt of release 9.9.9"
echo "ok   a missing release names the version"

start transient-failures
platform_archive="ember_1.2.3_${want%/*}_${want#*/}.tar.gz"
for file in latest 1.2.3/checksums.txt "1.2.3/$platform_archive"; do : >"$work/releases/$file.fail-once"; done
run PATH="$host:$base_path"
succeeds
installed "$home/.local/bin/ember" 1.2.3 "$want"
[ -z "$(find "$work/releases" -name '*.fail-once')" ] || fail "install.sh did not request again after a 503"
echo "ok   a 503 from /latest, checksums.txt or the archive is retried and the install succeeds"

start bad-version
run PATH="$host:$base_path" EMBER_VERSION='1.2.3/../../x'
fails
prints "EMBER_VERSION must be a release version"
echo "ok   EMBER_VERSION outside the version characters is refused"

start no-published-release
rm "$work/releases/latest"
run PATH="$host:$base_path"
fails
prints "no published release"
prints "set EMBER_VERSION"
echo 1.2.3 >"$work/releases/latest"
echo "ok   no published release asks for EMBER_VERSION"

start dry-run-fails
run PATH="$host:$base_path" EMBER_VERSION=1.3.0
succeeds
prints "ember setup --dry-run exited 2"
prints "Next: run '$home/.local/bin/ember setup'"
echo "ok   a failing setup --dry-run is reported, the install stands"

start read-only-dir
mkdir -p "$home/ro"
chmod 555 "$home/ro"
run PATH="$host:$base_path" EMBER_INSTALL_DIR="$home/ro"
fails
prints "cannot write to $home/ro"
prints "never uses sudo"
[ ! -e "$home/ro/ember" ] || fail "wrote $home/ro/ember"
echo "ok   an unwritable install directory fails without sudo"

for p in "Linux x86_64 0 linux/amd64" "Linux aarch64 0 linux/arm64" "Darwin x86_64 0 darwin/amd64" \
	"Darwin arm64 0 darwin/arm64" "Darwin x86_64 1 darwin/arm64"; do
	# shellcheck disable=SC2086 # p is four words
	set -- $p
	start "platform-$1-$2-$3"
	platform "$work/platform/$case_name" "$1" "$2" "$3"
	run PATH="$work/platform/$case_name:$base_path"
	succeeds
	installed "$home/.local/bin/ember" 1.2.3 "$4"
done
echo "ok   uname maps to the release platform, Rosetta to arm64"

for p in "MINGW64_NT-10.0 x86_64 install.ps1" "FreeBSD amd64 no ember release for FreeBSD" "Linux s390x no ember release for s390x"; do
	# shellcheck disable=SC2086 # p is several words
	set -- $p
	start "platform-$1-$2"
	platform "$work/platform/$case_name" "$1" "$2"
	run PATH="$work/platform/$case_name:$base_path"
	fails
	shift 2
	prints "$*"
	[ ! -e "$home/.local/bin" ] || fail "created $home/.local/bin"
done
echo "ok   Windows points to install.ps1, other platforms fail"

[ ! -e "$work/sudo-calls" ] || fail "install.sh called sudo: $(cat "$work/sudo-calls")"
echo "ok   sudo was never called"

echo "install.sh: all cases passed"
