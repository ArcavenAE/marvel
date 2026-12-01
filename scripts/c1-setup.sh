#!/usr/bin/env bash
# Fetch the tools the C1 recording needs into one directory, each pinned by tag
# or version and checked against a sha256 written here. Nothing is taken from a
# moving release, and nothing is run from a download before its checksum
# matches. Linux amd64 only, the platform of the Tapes runners.
#
#   scripts/c1-setup.sh <directory>
#
# The directory gets bin/ with director-mcp, nats-server, nats and
# director-tape-bus. The recording tape and scripts/c1-transcript.sh both call
# this script, so the two cannot drift apart on a pin.
set -euo pipefail

die() {
  echo "c1-setup: $*" >&2
  exit 1
}

dest=${1:-}
[[ -n "$dest" ]] || die "usage: c1-setup.sh <directory>"
[[ "$(uname -s)-$(uname -m)" == "Linux-x86_64" ]] || die "the pinned downloads are for linux amd64"
for tool in curl python3 sha256sum tar; do
  command -v "$tool" >/dev/null || die "$tool is not on PATH"
done

# director-mcp: the alpha release, by tag. Its checksums.txt lists the same
# sha256 for director-mcp-linux-amd64, and the downloaded file hashes to it.
shim_tag=director-mcp-alpha-20261128-212850-79f537e
shim_sha=43355d25089f87312b1ff132dbe094e16136627515815ba74a7fc5a6246cd077

# director-tape-bus: read at director commit 4fb0391b, the merge of #782 that
# added the file (2026-11-29). It is later than the release above (built from
# 79f537e, 2026-11-28), where the file does not exist. The script drives only
# nats-server and the nats CLI; the director-mcp sources are unchanged between
# the two commits, so the release shim is the one this script was written for.
# The sha256 is that of the file fetched from the URL below.
bus_commit=4fb0391b36c17f17b38de1dd7ea33d43fb20b065
bus_sha=17424cf260be7e6f0cb775ff212efdb2a76d0f56a06b14ed873f858847e8f807

# nats-server and the nats CLI: tagged releases, sha256 from their SHA256SUMS.
nats_server_version=v2.15.3
nats_server_sha=32e18c1e78d7ef4f86e483070eef3abb2647c3d4d67e29668077c7ad81da0797
natscli_version=v0.5.2
natscli_sha=9dddf92072bba154c11a08165718fb6ee42af1f25ce4f1bb284d2fc141abcff2

mkdir -p "$dest/bin" "$dest/dl"
dl="$dest/dl"

# fetch URL FILE SHA256 downloads FILE and refuses it unless its sha256 is SHA256.
fetch() {
  local url=$1 file=$2 sha=$3
  curl --fail --silent --show-error --location --retry 3 --output "$dl/$file" "$url"
  echo "$sha  $dl/$file" | sha256sum --check --status || die "$file does not match its pinned sha256 $sha"
}

fetch "https://github.com/ArcavenAE/director/releases/download/$shim_tag/director-mcp-linux-amd64" director-mcp "$shim_sha"
fetch "https://raw.githubusercontent.com/ArcavenAE/director/$bus_commit/scripts/director-tape-bus" director-tape-bus "$bus_sha"
fetch "https://github.com/nats-io/nats-server/releases/download/$nats_server_version/nats-server-$nats_server_version-linux-amd64.tar.gz" nats-server.tar.gz "$nats_server_sha"
fetch "https://github.com/nats-io/natscli/releases/download/$natscli_version/nats-${natscli_version#v}-linux-amd64.zip" nats.zip "$natscli_sha"

tar -xzf "$dl/nats-server.tar.gz" -C "$dl"
python3 -I -m zipfile -e "$dl/nats.zip" "$dl"

server=$(find "$dl" -name nats-server -type f -print -quit)
cli=$(find "$dl" -name nats -type f -print -quit)
[[ -n "$server" ]] || die "the nats-server archive holds no nats-server"
[[ -n "$cli" ]] || die "the natscli archive holds no nats"

cp "$dl/director-mcp" "$dest/bin/director-mcp"
cp "$dl/director-tape-bus" "$dest/bin/director-tape-bus"
cp "$server" "$dest/bin/nats-server"
cp "$cli" "$dest/bin/nats"
chmod 755 "$dest/bin/director-mcp" "$dest/bin/director-tape-bus" "$dest/bin/nats-server" "$dest/bin/nats"

echo "c1-setup: director-mcp $shim_tag, nats-server $nats_server_version, nats $natscli_version, director-tape-bus at $bus_commit" >&2
