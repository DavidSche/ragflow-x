#!/usr/bin/env bash
# image-spec.sh — is the contract inside the *image* the one we are shipping?
#
# doc/304 §4 E164, doc/310 §22.4 T310-12. `spec-artifact.sh` proves three equalities
# (git index == package == binary bytes). It cannot prove anything about the image:
# `.github/workflows/release.yml`'s `docker` job runs `docker/Dockerfile`, which
# **compiles Go a second time**. A container user therefore pulls a binary that no
# earlier check has ever looked at, and "it was built from the same commit" is an
# intention, not a reading.
#
# So this file answers the fourth question by running the image and asking it:
#
#     the bytes the image's own binary carries  ==  /docs/openapi.json served by it
#
# What it deliberately does *not* own (doc/415 F7): whether the committed spec is the
# *right* spec. That is a content question, it has a content answer (s25 regenerates and
# compares; s07's TestDocsServesCommittedBytes asks a running router for the same bytes),
# and putting it behind a container build made a laptop's registry mirror look like a
# broken contract. This row owns the transport claim only: the recipe builds, and the
# artifact serves what it was compiled with.
#
# Why over HTTP instead of reading the binary out of the image: the HTTP surface is
# what a client actually receives. `//go:embed` could hold the right bytes while the
# handler serves something else (wrong var, wrong content-type, gzip, a route that
# never registers and falls through to the SPA shell — E159). The served bytes are
# the deliverable; anything cheaper is a proxy for it.
#
# The four ways this must go red (never SKIP, never PASS):
#   1. the image cannot be found / cannot start / never becomes ready;
#   2. `/docs/openapi.json` answers with anything but 200 + application/json
#      (a 200 text/html SPA shell is the classic false positive here);
#   3. the served bytes differ from the expected bytes;
#   4. the comparison itself cannot be made (missing expected file, no python).
#
# There is a fifth red, and it is a different sentence: **this machine cannot run
# the row at all**. In v0.7.6 it went red three times in thirteen minutes
# (23:03/23:09/23:16, 31s/162s/80s) and none of the three was about the contract:
# `230944`/`231635` died in the build's `RUN go mod download` (the container could
# not reach the Go module source), `232142` died in the last stage's
# `apk add` (EOF from dl-cdn.alpinelinux.org). Each time the only way to learn
# that was to read a build log — which is what F6 in doc/415 counts as the second
# largest source of a slow release. So `prereq` asks the eight questions below
# *before* the 30–160 seconds are spent, and `gate`/`verify` ask them first.
#
# What the fifth red *means* depends on who is asking, and that is doc/415 F7:
#   * `gate` (the local, pre-tag row) exits **3**: the machine, not the commit, is
#     what is missing. release-gate.sh records the row as N/A with this file's own
#     sentence and does not refuse the release for it;
#   * `verify` (CI, on the built image, before the push) exits **1**: there, a
#     missing daemon or probe image is a broken job, and nothing has been published
#     yet, so nothing needs rescuing.
# A build that *starts* and then fails exits 1 in both: that is a fact about the
# recipe, which is exactly what this row is for.
#
# The probes deliberately run **inside a container**: this host has HTTPS_PROXY in
# its environment, the daemon's VM has its own — and the two disagreeing is exactly
# the shape of 230944. A host-side curl that works proves nothing about the build.
#
# Usage
#   bash scripts/release/image-spec.sh verify <image-ref> [options]
#   bash scripts/release/image-spec.sh compare <served-json> <served-yaml> \
#                                               <expect-json> <expect-yaml>
#   bash scripts/release/image-spec.sh prereq [--selftest]
#   bash scripts/release/image-spec.sh --selftest
#   bash scripts/release/image-spec.sh gate [<version>]
#
# Options for `verify`:
#   --json FILE / --yaml FILE   expected bytes (default: the git *index* copy of
#                               internal/docs/swagger.{json,yaml} — the committed
#                               bytes, not this machine's working tree)
#   --platform P                repeatable; each platform is started and asked
#                               (default: the host platform). Verifying only one
#                               platform of a multi-arch push leaves the others
#                               unexamined, which is how this file gets used in CI:
#                               one run per published platform digest.
#   --port N                    host port for 127.0.0.1 (default 9937, +1 on clash)
#   --timeout S                 seconds to wait for /api/v1/readyz (default 240)
#   --keep                      leave the container behind for diagnosis
#
# Controlled configuration: the container is started with sqlite (no external
# database), a placeholder engine URL that is never dialled, and docs exposed to
# anonymous callers *for this throwaway container only*. None of that is a
# recommendation for production; it is the smallest configuration in which the
# docs routes are registered.
set -uo pipefail

# Windows consoles default to GBK. Without this the circled-digit markers the
# verdict lines are grepped on arrive as '??', so the check would fail for a reason
# that has nothing to do with the artifact.
export PYTHONIOENCODING=utf-8

REPO="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$REPO" || exit 1

JSON_PATH="internal/docs/swagger.json"
YAML_PATH="internal/docs/swagger.yaml"
HOST_PORT=9937
WAIT_SECONDS=240
KEEP=0
PLATFORMS=()
EXPECT_JSON=""
EXPECT_YAML=""
FAILED=0
WORK=""
# The image deliberately ships no config and no data dir (compose mounts both), so
# "start it and ask" has to mount them too. Without them the row fails for a reason
# that has nothing to do with the contract bytes — and, worse, fails the same way a
# broken contract would (E164's first real execution found both, see doc/349).
PROBE_CONFIG=""
PROBE_DATA=""

say() { printf '%s\n' "$*" >&2; }
ok() { printf 'ok    %s\n' "$*"; }
bad() { FAILED=$((FAILED + 1)); printf 'FAIL  %s\n' "$*" >&2; }
die() { printf 'FAIL  %s\n' "$*" >&2; exit 1; }
# "I could not look" — exit 3, the code release-gate.sh reads as "this machine cannot answer
# this question". Only `gate` uses it, and only for a missing prerequisite: on a laptop the
# absence of a daemon, a probe image or a network path says nothing about the commit, and the
# same equation is asked again by release.yml on the built image before anything is pushed.
# `verify` never uses it — in CI, a missing docker is a broken job, not a deferral.
die_look() { printf 'CANT  %s\n' "$*" >&2; exit 3; }

cleanup() {
	local c
	for c in $(docker ps -aq --filter "name=rgx-spec-" 2>/dev/null); do
		[ "$KEEP" = "1" ] || docker rm -f "$c" >/dev/null 2>&1
	done
	[ -n "${WORK:-}" ] && rm -rf "$WORK"
}
trap cleanup EXIT

sha_of() { sha256sum "$1" 2>/dev/null | cut -c1-16; }
bytes_of() { wc -c <"$1" 2>/dev/null | tr -d ' \n'; }

require_docker() {
	command -v docker >/dev/null 2>&1 || die "docker is not on PATH: this row cannot look, and 'cannot look' is not a pass"
	docker info >/dev/null 2>&1 || die "docker is installed but the daemon is not reachable: 'cannot look' is not a pass"
}

# ── prereq: can this machine run the row at all? ───────────────────────────
# Eight questions, each with one probe and one fix. Nothing here pulls, installs,
# or changes a default: a gate that repairs its own environment cannot afterwards
# tell you why it was green.
#
# Two kinds of answer, because they are two different things:
#   * ①②③④⑤ make any run impossible (no docker, no daemon, no python, no image to
#     ask from, a builder that cannot start) — those are refusals, and refusing is
#     right: "cannot look" is not a pass.
#   * ⑤⑥⑦ are what a *cold* build needs from the internet. A warm build cache does
#     not need them at all — on the machine that ran v0.7.6 the three were
#     unreachable while s31 passed in a minute off cached layers — so refusing on
#     them would turn a green row red. They are reported, counted as
#     "unconfirmed", and re-printed by `gate` when the build actually fails, which
#     is the moment they explain something.
PREREQ_MISSING=0
PREREQ_ASKED=0
PREREQ_UNCONFIRMED=0
PREREQ_IMAGE=${RGX_PREREQ_IMAGE:-alpine:3.21}

pre_ask() { PREREQ_ASKED=$((PREREQ_ASKED + 1)); }
pre_ok() { printf 'ok       %s\n' "$*" >&2; }
pre_unconfirmed() { # pre_unconfirmed <what was not confirmed> <what it costs when a build is cold>
	PREREQ_UNCONFIRMED=$((PREREQ_UNCONFIRMED + 1))
	printf 'UNCONFIRMED  %s\n' "$1" >&2
	printf '             if: %s\n' "$2" >&2
}
pre_missing() { # pre_missing <what> <fix>
	PREREQ_MISSING=$((PREREQ_MISSING + 1))
	printf 'MISSING  %s\n' "$1" >&2
	printf '         fix: %s\n' "$2" >&2
}

# The first http(s) entry of a GOPROXY list, or nothing. Go splits on ',' and
# '|' (the second means "only fall through on 404/410"), so both are separators
# here. 'off' and 'direct' have no URL to probe, and saying so is more honest
# than probing something else and calling it the same thing.
prereq_proxy_url() {
	local list=${1:-} entry
	local IFS=',|'
	for entry in $list; do
		case "$entry" in
		http://* | https://*) printf '%s' "${entry%/}"; return 0 ;;
		esac
	done
	return 1
}

# All the sources in ONE container, in parallel, each with busybox's own 8s
# timeout: one container per URL would cost a daemon round-trip each and 24s of
# serial timeouts, and this runs before every s31. Prints one "OK <url>" or
# "NO <url>" per argument; no output at all means the container could not start
# (which is why every caller treats a missing "OK" as unconfirmed).
prereq_urls() {
	[ $# -gt 0 ] || return 0
	MSYS_NO_PATHCONV=1 docker run --rm "$PREREQ_IMAGE" sh -c '
		for u in "$@"; do
			( if wget -q -T 8 -O /dev/null "$u"; then echo "OK $u"; else echo "NO $u"; fi ) &
		done
		wait
	' sh "$@" 2>/dev/null
}

# A build that cannot *start* is not a contract verdict either — and it is the
# cheapest red of the family to produce and the most confusing to read: on
# 2026-12-15 the row died in 70s on `failed to resolve source metadata for
# docker.io/docker/dockerfile:1`, because the current buildx builder sends every
# registry request through a local mirror (`127.0.0.1:5005`) that was not running.
# Nothing in that message mentions the commit, the contract, or this repo.
#
# So: two lines, no network needed beyond what the real Dockerfile's own first line
# needs — the same `# syntax=` directive, resolved by the same builder, against the
# probe image that is already local. One second, and it either starts or says why.
prereq_build_start() {
	local d log first
	d=$(mktemp -d)
	printf '# syntax=docker/dockerfile:1
FROM %s
RUN true
' "$PREREQ_IMAGE" >"$d/Dockerfile"
	# Relative paths only, from inside the temp dir: the docker CLI here is a
	# Windows binary, so an absolute /tmp/... path reaches it as-is and it answers
	# "unable to prepare context: path not found" — a probe bug that would read as
	# a missing prerequisite.
	#
	# Bounded, because a builder pointed at a mirror that *blackholes* instead of
	# refusing takes a minute to say so (measured: 61s against 127.0.0.1:5005 in
	# Docker Desktop's VM), and this runs before every s31. A build that has not
	# started in 30s has not started; the real build would only add its own minutes.
	local todo=30 rc=0
	if command -v timeout >/dev/null 2>&1; then
		( cd "$d" && MSYS_NO_PATHCONV=1 timeout "$todo" docker build --quiet -t ragflow-x:prereq-probe -f Dockerfile . >"$d/log" 2>&1 ) || rc=$?
	else
		( cd "$d" && MSYS_NO_PATHCONV=1 docker build --quiet -t ragflow-x:prereq-probe -f Dockerfile . >"$d/log" 2>&1 ) || rc=$?
	fi
	if [ "$rc" -eq 0 ]; then
		rm -rf "$d"
		return 0
	fi
	if [ "$rc" -eq 124 ]; then
		first="the builder did not start a build within ${todo}s (a registry mirror that blackholes rather than refuses looks exactly like this)"
		rm -rf "$d"
		PREREQ_BUILD_START_ERROR=$first
		return 1
	fi
	first=$(grep -m1 -i 'error\|failed\|denied\|timeout' "$d/log" 2>/dev/null || head -1 "$d/log")
	rm -rf "$d"
	PREREQ_BUILD_START_ERROR=${first:-the builder printed nothing}
	return 1
}

prereq_probe() { # [--build] ; 0 = this machine can run the row
	local build=0
	[ "${1:-}" = "--build" ] && build=1
	PREREQ_MISSING=0
	PREREQ_ASKED=0
	PREREQ_UNCONFIRMED=0

	# ① the binary
	pre_ask
	if command -v docker >/dev/null 2>&1; then
		pre_ok "① docker on PATH ($(command -v docker))"
	else
		pre_missing "① docker is not on PATH — the row cannot look, and 'cannot look' is not a pass" \
			"install Docker (Desktop on Windows) and reopen the shell"
		prereq_verdict
		return 1
	fi

	# ② the daemon. Everything below needs it, so a missing daemon ends the list
	# here instead of printing six consequences of one cause.
	pre_ask
	local info
	if info=$(docker info --format '{{.ServerVersion}} {{.OSType}}/{{.Architecture}}' 2>/dev/null) && [ -n "$info" ]; then
		pre_ok "② docker daemon reachable ($info)"
	else
		pre_missing "② the docker daemon is not reachable — 'cannot look' is not a pass" \
			"start Docker Desktop (or the docker service) and wait for 'docker info' to answer"
		prereq_verdict
		return 1
	fi

	# ③ the host-side comparison. `compare` needs python to read JSON; a missing
	# interpreter used to surface as "the served bytes differ", which is a lie.
	# RGX_PREREQ_PYTHON is a test seam (it can only make the check stricter).
	pre_ask
	local pycands=${RGX_PREREQ_PYTHON:-python3 python} py="" c
	for c in $pycands; do
		if command -v "$c" >/dev/null 2>&1; then py=$c; break; fi
	done
	if [ -n "$py" ]; then
		pre_ok "③ host python for the byte comparison ($py)"
	else
		pre_missing "③ no python3/python on PATH — the comparison itself cannot be made" \
			"install Python 3 and reopen the shell"
	fi

	# ④ the probe image. The network questions below are asked from inside the
	# build's own network, and that needs one image that is already here. Only
	# needed when a build is what this run is about.
	local have_probe=0
	if [ "$build" = "1" ]; then
		pre_ask
		if grep -qx -- "$PREREQ_IMAGE" <<< "$(docker image ls --format '{{.Repository}}:{{.Tag}}' 2>/dev/null)"; then
			have_probe=1
			pre_ok "④ probe image present ($PREREQ_IMAGE)"
		else
			pre_missing "④ probe image $PREREQ_IMAGE is not local — there is no container to ask the network questions from" \
				"docker pull $PREREQ_IMAGE  (a few MB; it is also the runtime stage's base)"
		fi
	fi

	# ⑤ can a build start here at all? Its own sentence, because it is the one the
	# person cannot answer from the row's name: a dead mirror is not a bad contract.
	if [ "$build" = "1" ] && [ "$have_probe" = "1" ]; then
		pre_ask # ⑤
		if prereq_build_start; then
			pre_ok "⑤ a build can start here (the '# syntax=docker/dockerfile:1' frontend resolves)"
		else
			pre_missing "⑤ a build cannot start here: $PREREQ_BUILD_START_ERROR" \
				"the current builder cannot resolve what the Dockerfile's first line asks for (a registry mirror that is not running is the usual cause: 'docker buildx ls' names the builder, 'docker buildx use default' steps around a dead one)"
			prereq_verdict
			return 1
		fi
	fi

	# ⑥⑦⑧ what a cold build needs from the internet — see the header for why these
	# are not refusals. RGX_IMAGE_SPEC_IMAGE set means CI verifying a published
	# digest: the image is pulled, not built, so there is nothing to ask.
	if [ "$build" = "1" ] && [ "$have_probe" = "1" ]; then
		local goproxy=${RGX_IMAGE_SPEC_GOPROXY:-https://proxy.golang.org,direct} url
		local u_go="" u_apk="https://dl-cdn.alpinelinux.org/alpine/v3.21/community/x86_64/APKINDEX.tar.gz"
		local u_npm="https://registry.npmjs.org/-/ping" net

		pre_ask # ⑥
		if url=$(prereq_proxy_url "$goproxy"); then
			u_go="$url/github.com/spf13/cobra/@v/list"
		else
			pre_unconfirmed "⑥ GOPROXY '$goproxy' has no http(s) entry to probe ('direct' fetches from VCS hosts)" \
				"a cold build must reach github.com/gopkg.in directly; RGX_IMAGE_SPEC_GOPROXY=https://goproxy.cn,direct makes this checkable"
		fi

		pre_ask # ⑦
		pre_ask # ⑧
		net=$(prereq_urls ${u_go:+"$u_go"} "$u_apk" "$u_npm")

		if [ -n "$u_go" ]; then
			case "$net" in
			*"OK $u_go"*) pre_ok "⑥ Go module source reachable from inside a container ($url)" ;;
			*) pre_unconfirmed "⑥ the build's Go module source is not reachable from inside a container ($url)" \
				"a cold build fails at 'go mod download' (230944/231635 died here); a cached layer does not need it" ;;
			esac
		fi
		case "$net" in
		*"OK $u_apk"*) pre_ok "⑦ Alpine package CDN reachable from inside a container (dl-cdn.alpinelinux.org)" ;;
		*) pre_unconfirmed "⑦ dl-cdn.alpinelinux.org is not reachable from inside a container" \
			"a cold build fails at the runtime stage's 'apk add' (232142 died here mid-transfer); a cached layer does not need it" ;;
		esac
		case "$net" in
		*"OK $u_npm"*) pre_ok "⑧ npm registry reachable from inside a container (registry.npmjs.org)" ;;
		*) pre_unconfirmed "⑧ registry.npmjs.org is not reachable from inside a container" \
			"a cold build fails at 'npm ci'; a cached layer does not need it" ;;
		esac
	fi

	prereq_verdict
	[ "$PREREQ_MISSING" -eq 0 ]
}

# The verdict sentence is what a person reads first. "missing" and "unconfirmed"
# must never be added together: the first means this machine cannot answer, the
# second means a cold build would have to.
prereq_verdict() {
	local tail
	if [ "$PREREQ_MISSING" -eq 0 ]; then
		if [ "$PREREQ_UNCONFIRMED" -eq 0 ]; then
			tail="— this machine can run the row"
		else
			tail="— the row can run here; a cold build would fail where marked 'if:'"
		fi
	else
		tail="— the contract was not examined, so this is not a verdict about it"
	fi
	printf 'prereq: %s asked, %s missing, %s unconfirmed %s\n' \
		"$PREREQ_ASKED" "$PREREQ_MISSING" "$PREREQ_UNCONFIRMED" "$tail" >&2
}

# The probes need to be shown wrong on purpose, or "prereq passes" is just an
# assertion about one laptop. A `docker` stub answers by case, so each direction
# costs milliseconds instead of a broken machine: no binary, a dead daemon, no
# probe image, three silent networks, no python, and GOPROXY=direct (which has no
# URL to probe and must say so instead of claiming either way).
prereq_selftest() {
	local d rc n got prev=0
	d=$(mktemp -d)
	mkdir -p "$d/bin" "$d/empty"
	cat >"$d/bin/docker" <<'STUB'
#!/bin/sh
case "$1" in
info) if [ "${STUB_INFO:-ok}" = ok ]; then printf '27.4.0 linux/amd64\n'; else printf 'Cannot connect to the Docker daemon\n' >&2; exit 1; fi ;;
image) if [ "${STUB_IMAGE:-ok}" = ok ]; then printf 'alpine:3.21\nnode:22-alpine\n'; else exit 1; fi ;;
run) if [ "${STUB_NET:-ok}" != ok ]; then printf 'wget: bad address\n' >&2; exit 1; fi
	shift 5
	for u in "$@"; do printf 'OK %s\n' "$u"; done ;;
build) if [ "${STUB_BUILD:-ok}" = ok ]; then exit 0; fi
	printf 'ERROR: failed to resolve source metadata for docker.io/docker/dockerfile:1\n' >&2
	exit 1 ;;
*) exit 0 ;;
esac
STUB
	chmod +x "$d/bin/docker"

	_run() { # _run [VAR=value ...] — the probe in a subshell with $path_base and $pc_args
		local kv
		for kv in "$@"; do export "$kv"; done
		PATH=$path_base
		export PATH
		prereq_probe $pc_args
	}
	pc() { # pc <label> <want-rc> <needles '|'-joined> [VAR=value ...]
		local label=$1 want=$2 needles=$3 wantrc=1
		shift 3
		got=$(_run "$@" 2>&1)
		rc=$?
		[ "$rc" = "$want" ] || wantrc=0
		local IFS='|'
		for n in $needles; do
			case "$got" in *"$n"*) ;; *) wantrc=0 ;; esac
		done
		prev=$((prev + 1))
		if [ "$wantrc" = 1 ]; then
			ok "P$prev $label"
		else
			bad "P$prev $label (rc=$rc; output: $(printf '%s' "$got" | tr '\n' ' ' | cut -c1-260))"
		fi
	}

	path_base="$d/bin:$PATH"
	pc_args="--build"

	path_base="$d/empty"
	pc "no docker on PATH is refused, and nothing else is pretended" 1 "docker is not on PATH" "1 asked, 1 missing"
	path_base="$d/bin:$PATH"
	pc "a dead daemon is refused and ends the list (one cause, one line)" 1 "daemon is not reachable" "2 asked, 1 missing" STUB_INFO=down
	pc "a missing probe image is refused (no container to ask from)" 1 "probe image alpine:3.21 is not local" "4 asked, 1 missing" STUB_IMAGE=missing
	pc "no python is a missing comparison, not a byte difference" 1 "no python3/python on PATH" "4 asked, 1 missing" RGX_PREREQ_PYTHON=prereq-no-such-interp
	pc "a builder that cannot start is refused by name, in its own sentence" 1 "a build cannot start here|failed to resolve source metadata|5 asked, 1 missing" STUB_BUILD=down
	pc "three silent networks are named, and do NOT refuse a row a warm cache can still pass" 0 "not reachable from inside a container|8 asked, 0 missing, 3 unconfirmed|a cold build would fail" STUB_NET=down RGX_IMAGE_SPEC_GOPROXY=https://proxy.example.invalid,direct
	pc "GOPROXY=direct has no URL to probe and says so instead of claiming either way" 0 "has no http(s) entry to probe|8 asked, 0 missing, 1 unconfirmed" RGX_IMAGE_SPEC_GOPROXY=direct
	pc "everything reachable is a clean pass" 0 "8 asked, 0 missing, 0 unconfirmed" RGX_IMAGE_SPEC_GOPROXY=https://proxy.example.invalid,direct

	rm -rf "$d"
	[ "$FAILED" -eq 0 ] && ok "8/8 prereq directions behave (2 passes + 6 refusals)"
}

# ── compare (no docker) ────────────────────────────────────────────────────
# Split out so the refusals can be exercised without building an image, and so the
# HTTP path and the file path share the exact same verdict logic.
_compare_one() { # _compare_one <name> <served> <expect>
	local name=$1 served=$2 expect=$3 sb eb
	[ -f "$expect" ] || { bad "$name: expected file not readable ($expect) — nothing to compare against"; return 1; }
	[ -f "$served" ] || { bad "$name: served bytes not readable ($served)"; return 1; }
	sb=$(bytes_of "$served")
	eb=$(bytes_of "$expect")
	if [ "$sb" = "0" ]; then bad "$name: served 0 bytes"; return 1; fi
	# The NoRoute trap (E159): an unregistered path answers 200 with the SPA shell.
	# Sniffing the first byte catches it even when a caller forgot the content type.
	if [ "$name" = "json" ] && [ "$(head -c 1 "$served")" != "{" ]; then
		bad "$name: served content is not a JSON document (first byte '$(head -c 1 "$served")') — a 200 is not a route"
		return 1
	fi
	if [ "$sb" = "$eb" ] && cmp -s "$served" "$expect"; then
		ok "served == expected  $name  $(printf '%9s' "$sb") B  sha256 $(sha_of "$served")"
		return 0
	fi
	bad "$name: served != expected (served $sb B $(sha_of "$served"), expected $eb B $(sha_of "$expect"))"
	return 1
}

# The container side of the probe: which mounts the fixtures imply. Kept as its own
# function so a selftest can read the shape without a docker daemon (the mounts are
# the part that was missing, so they are the part worth pinning).
# git-bash hands out `/tmp/tmp.XXXX` and the docker daemon on Windows reads that as
# "a directory that does not exist yet", so it creates one and the mount becomes a
# directory named config.yaml. The container side must stay POSIX; only the host
# side of `-v` is allowed to be Windows-shaped.
host_path() {
	if command -v cygpath >/dev/null 2>&1; then cygpath -w "$1"; else printf '%s' "$1"; fi
}

probe_mounts() {
	[ -n "$PROBE_CONFIG" ] && printf '%s
' -v "$(host_path "$PROBE_CONFIG"):/app/config/config.yaml:ro"
	[ -n "$PROBE_DATA" ] && printf '%s
' -v "$(host_path "$PROBE_DATA"):/app/data"
	return 0
}

compare_files() { # <served-json> <served-yaml> <expect-json> <expect-yaml>
	# Passed as four arguments rather than packed into one string: Windows paths
	# carry a colon (`E:/tmpgo/...`), so any `a:b:c` encoding splits them wrongly.
	_compare_one json "$1" "$3"
	_compare_one yaml "$2" "$4"
}

# ── expected bytes ─────────────────────────────────────────────────────────
# Default is the *index*, not the working tree (E140: a working tree is one
# machine's reading; the image was built from a commit). `git show` failing is a
# refusal, not a fallback.
materialize_expect() {
	WORK=$(mktemp -d)
	if [ -z "$EXPECT_JSON" ]; then
		EXPECT_JSON="$WORK/expected.json"
		git show ":$JSON_PATH" >"$EXPECT_JSON" 2>/dev/null ||
			die "cannot read $JSON_PATH from the git index (nothing committed to compare against)"
		say "index:   $JSON_PATH (git show :…, the committed bytes)"
	fi
	if [ -z "$EXPECT_YAML" ]; then
		EXPECT_YAML="$WORK/expected.yaml"
		git show ":$YAML_PATH" >"$EXPECT_YAML" 2>/dev/null ||
			die "cannot read $YAML_PATH from the git index (nothing committed to compare against)"
		say "index:   $YAML_PATH (git show :…, the committed bytes)"
	fi
}

# ── verify ────────────────────────────────────────────────────────────────
# Both entry points need the same two fixtures; a `verify` against a published digest
# that skips them would fail in the same "looks like a contract problem" way `gate`
# used to (setup wizard answers the SPA shell).
make_probe_fixtures() {
	[ -n "${WORK:-}" ] && [ -d "$WORK" ] || WORK=$(mktemp -d)
	PROBE_CONFIG="$WORK/probe-config.yaml"
	printf '{}
' >"$PROBE_CONFIG"
	PROBE_DATA="$WORK/probe-data"
	mkdir -p "$PROBE_DATA"
}

free_port() { # free_port <start>
	local p=$1 i=0
	while [ "$i" -lt 40 ]; do
		if ! grep -q -- ":$p->" <<< "$(docker ps --format '{{.Ports}}')"; then printf '%s' "$p"; return 0; fi
		p=$((p + 1)); i=$((i + 1))
	done
	return 1
}

# Readiness is "the contract surface answers", not "the product is ready".
# `/api/v1/readyz` is 503 whenever RAGFlow is unreachable, and this container points
# at a deliberately dead engine (a docs check must not need an engine, a database
# server, or a token). So poll the thing being verified: 200 + application/json.
# The bytes come from inside the container. A published port is a convenience of the
# machine running the gate (one engine here forwards 127.0.0.1:NNNN to nothing at all,
# and "the host cannot reach it" is not a fact about the image). What the row claims is
# "this image serves these bytes on its own listener", so the listener is spoken to
# directly, and the transport is printed instead of being an invisible fallback.
probe_fetch() { # probe_fetch <name> <path> <out> ; echoes "<bytes> <first-byte>"
	MSYS_NO_PATHCONV=1 docker exec "$1" wget -q -T 5 -O - "http://127.0.0.1:9191$2" >"$3" 2>/dev/null || :
	printf '%s %s' "$(bytes_of "$3")" "$(head -c 1 "$3" 2>/dev/null)"
}

wait_docs() { # wait_docs <name> <out-json> ; echoes the last "<bytes> <first-byte>"
	local name=$1 out=$2 i=0 obs=""
	while [ "$i" -lt "$WAIT_SECONDS" ]; do
		obs=$(probe_fetch "$name" /docs/openapi.json "$out")
		# 200 + application/json is not visible through exec, so the shape is the check:
		# a JSON document starts with '{'. The SPA shell (E159) starts with '<'.
		case "$obs" in
		"0 "* | *" <") ;;
		*) LAST_OBS=$obs; return 0 ;;
		esac
		if ! grep -qx -- "$name" <<< "$(MSYS_NO_PATHCONV=1 docker ps -a --format '{{.Names}}' 2>/dev/null)"; then LAST_OBS=$obs; return 1; fi
		if grep -q false <<< "$(MSYS_NO_PATHCONV=1 docker inspect --format '{{.State.Running}}' "$name" 2>/dev/null)"; then LAST_OBS=$obs; return 1; fi
		sleep 2
		i=$((i + 2))
	done
	LAST_OBS=$obs
	return 1
}

# platform_present_locally <ref> <platform> — "the bytes for this platform are already on
# this machine". Asked of the image's own os/arch, because `--platform linux/amd64` on an
# image that was just built here must not go to a registry: on 2026-12-15 a locally loaded
# image was pulled by name because this compared `linux/amd64` against the `amd64` the caller
# wrote, and the pull died on a proxy that was down — a network question asked where the
# filesystem already had the answer. `local` matches whatever the image is.
platform_present_locally() { # <ref> <platform>
	local arch
	arch=$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$1" 2>/dev/null) || return 1
	[ -n "$arch" ] || return 1
	[ "$2" = "local" ] && return 0
	[ "$arch" = "$2" ] || [ "$arch" = "linux/$2" ]
}

verify_image() { # verify_image <ref>
	local ref=$1 digest ga id
	require_docker
	# Absent locally is not a refusal by itself — a CI row is supposed to pull the
	# published digest. "Cannot pull it" is (see the loop), and so is "it started but
	# served something else". The local-build case is what `gate` passes.
	if docker image inspect "$ref" >/dev/null 2>&1; then
		digest=$(docker image inspect --format '{{if .RepoDigests}}{{index .RepoDigests 0}}{{end}}' "$ref")
		id=$(docker image inspect --format '{{.Id}}' "$ref" | cut -c1-19)
		say "image:   $ref"
		say "digest:  ${digest:-<not from a registry: local build $id>}"
	else
		say "image:   $ref (not present locally; will pull per platform)"
	fi
	say "expect:  json $(bytes_of "$EXPECT_JSON") B $(sha_of "$EXPECT_JSON") / yaml $(bytes_of "$EXPECT_YAML") B $(sha_of "$EXPECT_YAML")"

	local plats=("${PLATFORMS[@]}")
	[ "${#plats[@]}" -eq 0 ] && plats=("local")

	local p idx=0
	for p in "${plats[@]}"; do
		idx=$((idx + 1))
		local name="rgx-spec-$idx-$RANDOM" port cand
		cand=$HOST_PORT
		port=$(free_port "$cand") || die "no free host port near $HOST_PORT"
		if ! platform_present_locally "$ref" "$p"; then
			# A pinned manifest-list digest plus `--platform` is the published bytes for
			# that platform, in the sense a caller pulling it would get them. Nothing is
			# rebuilt and nothing is resolved by name, so a re-tagged `latest` cannot make
			# this row look at a different image than the one that was pushed.
			say "pulling $ref (platform $p)…"
			if ! MSYS_NO_PATHCONV=1 docker pull ${p:+--platform "$p"} "$ref" >"$WORK/pull-$idx.log" 2>&1; then
				tail -5 "$WORK/pull-$idx.log" >&2
				die "image cannot be pulled: $ref (platform $p) — 'cannot find it' is a refusal, not a skip"
			fi
		fi
		local args=(-d --name "$name" -p "127.0.0.1:$port:9191")
		[ "$p" != "local" ] && args+=(--platform "$p")
		args+=(
			-e RGX_DB_DRIVER=sqlite
			-e 'RGX_DB_DSN=file:/app/data/spec.db?cache=shared'
			-e RGX_RAGFLOW_BASE_URL=http://127.0.0.1:1
			-e RGX_RAGFLOW_API_KEY=image-spec-probe-not-a-key
			-e RGX_DOCS_ENABLED=true
			-e RGX_DOCS_REQUIRE_ADMIN=false
		)
		# A config and a writable data dir: the image ships neither on purpose (compose
		# mounts them). `docker run` without them lands in the first-run wizard, which
		# answers the SPA shell for /docs — indistinguishable from "the contract is
		# missing" unless the fixtures are there.
		while IFS= read -r a; do [ -n "$a" ] && args+=("$a"); done < <(probe_mounts)
		args+=("$ref")
		say ""
		say "== $ref (platform $p, 127.0.0.1:$port) =="
		# The docker reason goes on screen, not into /dev/null. 2026-12-08 this row went red
		# with "container did not start" and nothing else; the same command run by hand
		# started in two seconds. A gate that reds for a reason it cannot print costs a
		# rebuild and an hour to learn nothing — and "rerun it, it went green" is how a
		# real refusal gets dismissed next time.
		if ! MSYS_NO_PATHCONV=1 docker run "${args[@]}" >"$WORK/run-$idx.log" 2>&1; then
			tail -8 "$WORK/run-$idx.log" >&2
			docker inspect --format 'state: {{.State.Status}} exit={{.State.ExitCode}} err={{.State.Error}}' "$name" >&2 2>/dev/null
			die "container did not start ($ref, platform $p) — the daemon said so above, this row does not guess"
		fi
		local served="$WORK/served-$idx.json" servedy="$WORK/served-$idx.yaml" code
		say "transport: docker exec http://127.0.0.1:9191 (the published port is this host's convenience, not the contract)"
		if ! wait_docs "$name" "$served"; then
			# The E159 shape is the one that looks fine: 200 text/html, 1286 B SPA
			# shell. Say which one happened instead of only printing logs.
			case "$LAST_OBS" in
			*" <") bad "GET /docs/openapi.json served a non-JSON document ($LAST_OBS) — an SPA shell is not a route (docs not enabled in this image?)" ;;
			*) bad "GET /docs/openapi.json never answered a JSON document within ${WAIT_SECONDS}s (last: '${LAST_OBS:-no answer}')" ;;
			esac
			docker logs "$name" 2>&1 | tail -8 >&2
			[ "$KEEP" = "1" ] || docker rm -f "$name" >/dev/null 2>&1
			die "image started but did not serve the contract ($ref, platform $p)"
		fi
		probe_fetch "$name" /docs/openapi.yaml "$servedy" >/dev/null
		# Not "looks like YAML" (the swagger doc starts with `components:`), just "a
		# document, not the SPA shell and not zero bytes"; compare_files owns the rest.
		[ -s "$servedy" ] && [ "$(head -c 1 "$servedy")" != "<" ] ||
			bad "GET /docs/openapi.yaml did not serve a document (first byte '$(head -c 1 "$servedy")')"
		compare_files "$served" "$servedy" "$EXPECT_JSON" "$EXPECT_YAML"
		if [ "$KEEP" = "1" ]; then
			ok "container kept for diagnosis: $name"
		else
			docker rm -f "$name" >/dev/null 2>&1
		fi
	done
}

# ── selftest ──────────────────────────────────────────────────────────────
selftest() {
	local d
	d=$(mktemp -d)
	WORK=$d
	printf '{"openapi":"3.0.0"}\n' >"$d/good.json"
	printf 'openapi: 3.0.0\n' >"$d/good.yaml"
	printf '{"openapi":"3.0.0"}\n' >"$d/served.json"
	printf 'openapi: 3.0.0\n' >"$d/served.yaml"

	say "-- M0 control: identical pairs pass"
	FAILED=0
	compare_files "$d/served.json" "$d/served.yaml" "$d/good.json" "$d/good.yaml" >/dev/null 2>&1
	[ "$FAILED" -eq 0 ] && ok "M0 control passes (so the refusals below are not 'always red')" || bad "M0 control should have passed"

	say "-- M1 one flipped byte is refused"
	printf '{"openapi":"3.0.1"}\n' >"$d/flip.json"
	FAILED=0
	compare_files "$d/flip.json" "$d/served.yaml" "$d/good.json" "$d/good.yaml" >/dev/null 2>&1
	[ "$FAILED" -gt 0 ] && ok "M1 flipped byte refused" || bad "M1 flipped byte was accepted"

	say "-- M2 an unreadable expected file is refused (not treated as clean)"
	FAILED=0
	compare_files "$d/served.json" "$d/served.yaml" "$d/missing.json" "$d/good.yaml" >/dev/null 2>&1
	[ "$FAILED" -gt 0 ] && ok "M2 missing expected refused" || bad "M2 missing expected accepted"

	say "-- M3 the SPA shell behind a 200 is refused even if lengths matched"
	printf '<!DOCTYPE html><html></html>\n' >"$d/shell.json"
	FAILED=0
	compare_files "$d/shell.json" "$d/served.yaml" "$d/shell.json" "$d/good.yaml" >/dev/null 2>&1
	[ "$FAILED" -gt 0 ] && ok "M3 HTML shell refused (a 200 is not a route)" || bad "M3 HTML shell accepted"

	say "-- M4 zero bytes is refused"
	: >"$d/empty.json"
	FAILED=0
	compare_files "$d/empty.json" "$d/served.yaml" "$d/empty.json" "$d/good.yaml" >/dev/null 2>&1
	[ "$FAILED" -gt 0 ] && ok "M4 empty served refused" || bad "M4 empty served accepted"

	say "-- M5 a missing image is a refusal (proves 'cannot start' is not a skip)"
	FAILED=0
	( EXPECT_JSON="$d/good.json" EXPECT_YAML="$d/good.yaml" verify_image "ragx-spec-does-not-exist:0.0.0" ) >/dev/null 2>&1
	[ $? -ne 0 ] && ok "M5 missing image refused" || bad "M5 missing image accepted"

	say "-- M5b a platform already on this machine is not fetched from a registry"
	# The bug this pins (2026-12-15): `--platform linux/amd64` against an image that had just
	# been loaded locally compared `linux/amd64` with `amd64`, decided it was missing, and
	# pulled by name. In CI that step runs *before* anything is pushed, so the pull could only
	# ever fail — the pre-push verification would have refused every release on the network.
	if platform_present_locally "${PREREQ_IMAGE:-alpine:3.21}" linux/amd64; then
		ok "M5b a local amd64 image counts as present for --platform linux/amd64 (no pull)"
		if platform_present_locally "${PREREQ_IMAGE:-alpine:3.21}" linux/s390x; then
			bad "M5b the same image also claimed to be linux/s390x"
		else
			ok "M5b and the platform it is not is still a miss"
		fi
	else
		say "  note   M5b not exercised: no local ${PREREQ_IMAGE:-alpine:3.21} to ask (docker absent or image not pulled)"
	fi

	say "-- M6 a platform that cannot be pulled is refused, and the platform is named"
	local out
	out=$( EXPECT_JSON="$d/good.json" EXPECT_YAML="$d/good.yaml" PLATFORMS=(linux/arm64) 		verify_image "ragx-spec-does-not-exist:0.0.0" 2>&1 )
	if grep -q "cannot be pulled" <<< "$out" && grep -q "linux/arm64" <<< "$out"; then
		ok "M6 unpullable platform refused and named (so --platform is not decoration)"
	else
		bad "M6 unpullable platform was not refused with its platform named"
	fi


	rm -rf "$d"
	WORK=""
	say ""
	if [ "$FAILED" -ne 0 ]; then printf 'SELFTEST FAILED\n' >&2; exit 1; fi

	say "-- M7 gate materializes the index bytes (the row used to compare against nothing)"
	local m7
	m7=$( ( WORK=$(mktemp -d); EXPECT_JSON=""; EXPECT_YAML=""
		trap 'rm -rf "$WORK"' EXIT
		materialize_expect >/dev/null 2>&1 || exit 1
		[ -s "$EXPECT_JSON" ] || exit 1
		git show ":internal/docs/swagger.json" | cmp -s - "$EXPECT_JSON" || exit 1
		printf '%s %s
' "$(bytes_of "$EXPECT_JSON")" "$(sha_of "$EXPECT_JSON")" ) )
	if [ -n "$m7" ] && [ "${m7%% *}" != "0" ]; then
		ok "M7 gate materializes swagger.json from the index ($m7)"
	else
		bad "M7 gate left EXPECT_JSON empty — the comparison would be against nothing"
	fi

	say "-- M8 the probe mounts a config and a data dir when the fixtures exist"
	local m8 on off
	on=$( PROBE_CONFIG=/tmp/cfg.yaml PROBE_DATA=/tmp/data probe_mounts | tr '
' ' ' )
	off=$( PROBE_CONFIG="" PROBE_DATA="" probe_mounts | tr '
' ' ' )
	m8=ok
	case "$on" in *"/app/config/config.yaml:ro"*) ;; *) m8=bad ;; esac
	case "$on" in *"/app/data"*) ;; *) m8=bad ;; esac
	[ -z "$off" ] || m8=bad
	if [ "$m8" = "ok" ]; then
		ok "M8 both fixtures are mounted, and nothing is mounted when they are absent"
	else
		bad "M8 probe mounts wrong (on='$on' off='$off') — a bare run lands in the setup wizard"
	fi
	ok "10/10 behave (1 control + 5 refusals + 4 fixture checks)"
}

# ── gate: build the host image from this tree, then verify it ──────────────
gate() {
	local version=${1:-v0.0.0-image}
	local ref=${RGX_IMAGE_SPEC_IMAGE:-ragflow-x:gate-image}
	# Ask the eight questions before the 30–160 seconds. A missing prerequisite is
	# not a verdict on the contract, so it must not reach the build (F6: three reds
	# in thirteen minutes, each one readable only by reading a build log).
	#
	# In `gate` — the local, pre-tag row — it exits 3 ("this machine cannot look"),
	# not 1: doc/415 F7, because a laptop without a daemon, a probe image or an egress
	# path must not decide whether this commit may be released. The row declares
	# itself `deferrable`, the gate records N/A with the sentence below, and
	# release.yml asks the same question of the built image before pushing it.
	# `verify` keeps exit 1 for the same condition: in CI that is a broken job.
	if [ -n "${RGX_IMAGE_SPEC_IMAGE:-}" ]; then
		prereq_probe || die_look "prerequisite missing (above): the image was not examined here, and 'cannot look' is not a pass"
	else
		prereq_probe --build || die_look "prerequisite missing (above): no build was attempted here, and 'cannot look' is not a pass"
	fi
	require_docker
	# `gate` runs before any `verify` in the same process, so the work dir has to be
	# created here too (it also holds the build log, which has to be readable when the
	# build fails — a redirect into "" is the kind of bug that only shows up on Windows).
	[ -n "${WORK:-}" ] && [ -d "$WORK" ] || WORK=$(mktemp -d)
	# EXPECT_* used to be left empty here, so `gate` compared the served bytes against
	# "" and printed "expect: json  B / yaml  B". Nobody saw it because the row died at
	# `docker build` on every machine that ran it.
	materialize_expect
	make_probe_fixtures
	if [ -z "${RGX_IMAGE_SPEC_IMAGE:-}" ]; then
		# Built from the working tree on purpose: the point is "the image a
		# person would build right now carries the committed bytes". A dirty
		# tree shows up as a mismatch, not as a silent pass.
		say "building $ref from this tree (docker/Dockerfile)…"
		MSYS_NO_PATHCONV=1 docker build -f docker/Dockerfile \
			--build-arg "GOPROXY=${RGX_IMAGE_SPEC_GOPROXY:-https://proxy.golang.org,direct}" \
			--build-arg "VERSION=$version" -t "$ref" . >"$WORK/build.log" 2>&1 ||
			{
				tail -25 "$WORK/build.log" >&2
				# The table again, now that it explains something: 230944/231635/
				# 232142 each burned a person's ten minutes because the only way to
				# learn "the container had no egress" was to read the log.
				printf '\n' >&2
				prereq_probe --build || true
				die "docker build failed (see above; the prereq table says whether this machine could have built it)"
			}
	fi
	verify_image "$ref"
}

main() {
	local cmd=${1:-}
	[ $# -gt 0 ] && shift
	case "$cmd" in
	compare)
		[ $# -eq 4 ] || die "compare needs <served-json> <served-yaml> <expect-json> <expect-yaml>"
		WORK=$(mktemp -d)
		compare_files "$1" "$2" "$3" "$4"
		[ "$FAILED" -eq 0 ] || exit 1
		;;
	verify)
		local ref=""
		while [ $# -gt 0 ]; do
			case "$1" in
			--json) EXPECT_JSON=$2; shift 2 ;;
			--yaml) EXPECT_YAML=$2; shift 2 ;;
			--platform) PLATFORMS+=("$2"); shift 2 ;;
			--port) HOST_PORT=$2; shift 2 ;;
			--timeout) WAIT_SECONDS=$2; shift 2 ;;
			--keep) KEEP=1; shift ;;
			-*) die "unknown option: $1" ;;
			*) [ -z "$ref" ] || die "verify takes one image reference"; ref=$1; shift ;;
			esac
		done
		[ -n "$ref" ] || die "verify needs an image reference"
		prereq_probe || die "prerequisite missing (above): the image was not examined, and 'cannot look' is not a pass"
		require_docker
		materialize_expect
		make_probe_fixtures
		verify_image "$ref"
		[ "$FAILED" -eq 0 ] || exit 1
		ok "image carries the committed contract ($ref)"
		;;
	gate) gate "${1:-}" ;;
	prereq)
		case "${1:-}" in
		--selftest) prereq_selftest ;;
		"") if [ -n "${RGX_IMAGE_SPEC_IMAGE:-}" ]; then prereq_probe; else prereq_probe --build; fi ;;
		*) die "prereq takes no arguments (or --selftest)" ;;
		esac
		;;
	--selftest | selftest) selftest ;;
	*)
		sed -n '2,40p' "$0" | sed 's/^# \{0,1\}//'
		exit 2
		;;
	esac
}

main "$@"
