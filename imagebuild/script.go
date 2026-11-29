package imagebuild

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/hazame-hub/accretion/bootstrap"
)

// ResultPrefix starts the one line of a build's output that reports what it
// made. Everything before it is the build's log.
const ResultPrefix = "ACCRETE_BUILD_RESULT "

// ExitMissingTools is the script's exit status when a tool it needs is not
// installed: the builder is not ready, nothing was attempted.
const ExitMissingTools = 3

// Script renders the build as one bash script. It validates the recipe
// first; every value the script carries passed Validate and is quoted.
//
// Where it works is set by the environment it runs in: ACCRETE_BUILD_ROOT
// (default /var/tmp/accrete-build) holds the download cache and one work
// directory per recipe digest, and ACCRETE_BUILD_OUT (default the work
// directory's out/) receives the artifact.
func Script(r Recipe) (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	w := &script{r: r}
	w.header()
	switch r.Spec.Format {
	case FormatISO:
		if err := w.iso(); err != nil {
			return "", err
		}
	case FormatQCOW2:
		w.disk()
	case FormatOCI:
		if err := w.container(); err != nil {
			return "", err
		}
	}
	return w.b.String(), nil
}

// Kickstart is the kickstart an iso recipe embeds: its own, or the one
// rendered from its install section.
func Kickstart(r Recipe) (string, error) {
	if r.Spec.ISO == nil {
		return "", fmt.Errorf("imagebuild: %s is not an iso recipe", r.Metadata.Name)
	}
	if r.Spec.ISO.Kickstart != "" {
		ks := r.Spec.ISO.Kickstart
		if !strings.HasSuffix(ks, "\n") {
			ks += "\n"
		}
		return ks, nil
	}
	in := r.Spec.ISO.Install
	finish := in.Finish
	if finish == "" {
		finish = "reboot"
	}
	profile := in.Profile
	return bootstrap.RenderInstallerKickstart(bootstrap.InstallerKickstart{
		Hostname:   in.Hostname,
		Disk:       in.Disk,
		Finish:     finish,
		GuestAgent: in.GuestAgent,
		Header:     fmt.Sprintf("Written by accrete for the installer image %s (recipe %s).", r.Metadata.Name, r.Digest()[:12]),
	}, &profile)
}

// Containerfile is the file an oci recipe builds with. Files are copied from
// files/<n> in the build context.
func Containerfile(r Recipe) (string, error) {
	c := r.Spec.Container
	if c == nil {
		return "", fmt.Errorf("imagebuild: %s is not an oci recipe", r.Metadata.Name)
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("# Written by accrete for the image %s (recipe %s). Edit the recipe, not this.", r.Metadata.Name, r.Digest()[:12])
	line("FROM %s", r.Spec.Source.Image)
	labels := map[string]string{
		"org.opencontainers.image.title": r.Metadata.Name,
		"io.accretion.recipe":            r.Digest(),
	}
	if r.Metadata.Description != "" {
		labels["org.opencontainers.image.description"] = r.Metadata.Description
	}
	for k, v := range c.Labels {
		labels[k] = v
	}
	for _, k := range sortedKeys(labels) {
		line("LABEL %s=%s", k, dockerQuote(labels[k]))
	}
	for _, k := range sortedKeys(c.Env) {
		line("ENV %s=%s", k, dockerQuote(c.Env[k]))
	}
	if len(c.Packages) > 0 {
		pk := strings.Join(c.Packages, " ")
		// The base image decides the package manager; none found is an error,
		// never a silently empty layer.
		line("RUN set -e; if command -v dnf >/dev/null 2>&1; then dnf -y install %[1]s && dnf clean all; "+
			"elif command -v microdnf >/dev/null 2>&1; then microdnf -y install %[1]s && microdnf clean all; "+
			"elif command -v apt-get >/dev/null 2>&1; then apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends %[1]s && rm -rf /var/lib/apt/lists/*; "+
			"elif command -v apk >/dev/null 2>&1; then apk add --no-cache %[1]s; "+
			"else echo 'accrete: the base image has no dnf, microdnf, apt-get or apk to install packages with' >&2; exit 1; fi", pk)
	}
	for n, f := range c.Files {
		dst, _ := json.Marshal([]string{fmt.Sprintf("files/%d", n), f.Path})
		line("COPY %s", dst)
		mode := f.Permissions
		if mode == "" {
			mode = "0644"
		}
		cmd := "chmod " + mode + " " + shellQuote(f.Path)
		if f.Owner != "" {
			cmd += " && chown " + f.Owner + " " + shellQuote(f.Path)
		}
		line("RUN %s", cmd)
	}
	if c.WorkDir != "" {
		line("WORKDIR %s", c.WorkDir)
	}
	for _, cmd := range c.Run {
		line("RUN %s", cmd)
	}
	if c.User != "" {
		line("USER %s", c.User)
	}
	for _, p := range c.Expose {
		line("EXPOSE %d", p)
	}
	if len(c.Entrypoint) > 0 {
		j, _ := json.Marshal(c.Entrypoint)
		line("ENTRYPOINT %s", j)
	}
	if len(c.Cmd) > 0 {
		j, _ := json.Marshal(c.Cmd)
		line("CMD %s", j)
	}
	return b.String(), nil
}

type script struct {
	r Recipe
	b strings.Builder
}

func (w *script) line(format string, args ...any) { fmt.Fprintf(&w.b, format+"\n", args...) }

// blob writes data to file through a quoted here-document, base64 so no byte
// of it is ever read by the shell.
func (w *script) blob(file string, data []byte) {
	w.line("base64 -d > %s <<'ACCRETE_BLOB'", file)
	w.line("%s", wrap(base64.StdEncoding.EncodeToString(data), 76))
	w.line("ACCRETE_BLOB")
}

func (w *script) header() {
	r := w.r
	w.line("#!/usr/bin/env bash")
	w.line("# accrete image build %s (%s), recipe %s.", r.Metadata.Name, r.Spec.Format, r.Digest())
	w.line("# Rendered from the recipe by accrete: edit the recipe, not this.")
	w.line("set -euo pipefail")
	w.line("umask 022")
	w.line("RECIPE=%s", r.Digest())
	w.line("NAME=%s", shellQuote(r.Metadata.Name))
	w.line(`ROOT="${ACCRETE_BUILD_ROOT:-/var/tmp/accrete-build}"`)
	w.line(`WORK="$ROOT/$NAME-${RECIPE:0:12}"`)
	w.line(`CACHE="$ROOT/cache"`)
	w.line(`OUT="${ACCRETE_BUILD_OUT:-$WORK/out}"`)
	w.line(`step() { printf '==> %%s\n' "$*"; }`)
	w.line(`fail() { printf 'accrete-build: %%s\n' "$*" >&2; exit 1; }`)
	// Paths land in the result's JSON: keep them to characters that need no
	// escaping there.
	w.line(`for d in "$ROOT" "$OUT"; do case "$d" in /*) ;; *) fail "$d is not an absolute path";; esac; case "$d" in *[!A-Za-z0-9._/+-]*) fail "$d holds a character other than letters, digits and ._/+-";; esac; done`)
	w.line(`clean() { local s; s=$(tr -cd 'A-Za-z0-9._+:~@/-'); printf '%%s' "${s:0:200}"; }`)
	w.line(`cleanv() { local s; s=$(tr -cd 'A-Za-z0-9._+:~@/, -'); printf '%%s' "${s:0:200}"; }`)
	w.line(`pkgver() { { rpm -q --qf '%%{NAME}-%%{VERSION}-%%{RELEASE}' "$1" 2>/dev/null || dpkg-query -W -f '${Package}-${Version}' "$1" 2>/dev/null || echo UNKNOWN; } | clean; }`)
	w.line(`missing=()`)
	w.line(`need() { command -v "$1" >/dev/null 2>&1 || missing+=("$1 (package $2)"); }`)
	w.line(`need bash bash; need base64 coreutils; need sha256sum coreutils; need stat coreutils`)
	switch r.Spec.Format {
	case FormatISO:
		w.need()
		w.line(`need mkksiso lorax; need xorriso xorriso`)
	case FormatQCOW2:
		w.need()
		w.line(`need virt-customize guestfs-tools; need virt-sysprep guestfs-tools; need qemu-img qemu-img`)
		switch compression(w.r.Spec.Source) {
		case "xz":
			w.line(`need xz xz`)
		case "gz":
			w.line(`need gzip gzip`)
		case "bz2":
			w.line(`need bzip2 bzip2`)
		}
	case FormatOCI:
		c := r.Spec.Container
		if c.Builder != "" {
			w.line(`need %s %s`, c.Builder, c.Builder)
		} else {
			w.line(`BUILDER=""; for b in podman buildah docker; do if command -v "$b" >/dev/null 2>&1; then BUILDER=$b; break; fi; done`)
			w.line(`[ -n "$BUILDER" ] || missing+=("podman, buildah or docker (one of them)")`)
		}
	}
	w.line(`if [ ${#missing[@]} -gt 0 ]; then printf 'accrete-build: this machine cannot build %%s: missing %%s\n' "$NAME" "${missing[*]}" >&2; exit %d; fi`, ExitMissingTools)
	w.line(`mkdir -p "$WORK" "$CACHE" "$OUT"`)
	w.line(`step "building $NAME (%s) in $WORK"`, r.Spec.Format)
}

func (w *script) need() {
	if w.r.Spec.Source.URL != "" {
		w.line(`need curl curl`)
	}
}

// fetch leaves the verified source at $SRC.
func (w *script) fetch() {
	s := w.r.Spec.Source
	w.line(`WANT=%s`, s.SHA256)
	if s.Path != "" {
		w.line(`SRC=%s`, shellQuote(s.Path))
		w.line(`[ -f "$SRC" ] || fail "the source $SRC is not on this machine"`)
		w.line(`step "checking the SHA-256 of $SRC"`)
		w.line(`GOT=$(sha256sum < "$SRC" | cut -d' ' -f1)`)
		w.line(`[ "$GOT" = "$WANT" ] || fail "the source $SRC has SHA-256 $GOT, the recipe pins $WANT"`)
		return
	}
	w.line(`SRC="$CACHE/sha256-$WANT"`)
	w.line(`if [ -f "$SRC" ] && [ "$(sha256sum < "$SRC" | cut -d' ' -f1)" = "$WANT" ]; then`)
	w.line(`  step "source already downloaded and verified"`)
	w.line(`else`)
	w.line(`  step "downloading %s"`, s.URL)
	w.line(`  curl -fL --retry 3 --silent --show-error -o "$SRC.part" %s`, shellQuote(s.URL))
	w.line(`  GOT=$(sha256sum < "$SRC.part" | cut -d' ' -f1)`)
	w.line(`  if [ "$GOT" != "$WANT" ]; then rm -f "$SRC.part"; fail "the download has SHA-256 $GOT, the recipe pins $WANT: refused"; fi`)
	w.line(`  mv "$SRC.part" "$SRC"`)
	w.line(`fi`)
}

func (w *script) iso() error {
	ks, err := Kickstart(w.r)
	if err != nil {
		return err
	}
	w.fetch()
	w.line(`step "writing the kickstart"`)
	w.blob(`"$WORK/ks.cfg"`, []byte(ks))
	w.line(`if command -v ksvalidator >/dev/null 2>&1; then step "validating the kickstart"; ksvalidator "$WORK/ks.cfg"; else step "ksvalidator (pykickstart) is not installed: the kickstart is not validated before the build"; fi`)
	w.line(`ART="$OUT/$NAME.iso"`)
	w.line(`rm -f "$ART" "$ART.part"`)
	args := ""
	if ka := w.r.Spec.ISO.KernelArgs; len(ka) > 0 {
		args = " -c " + shellQuote(strings.Join(ka, " "))
	}
	w.line(`step "embedding the kickstart with mkksiso"`)
	w.line(`mkksiso --ks "$WORK/ks.cfg"%s "$SRC" "$ART.part"`, args)
	w.line(`mv "$ART.part" "$ART"`)
	w.line(`cp "$WORK/ks.cfg" "$OUT/$NAME.ks.cfg"`)
	w.line(`TOOL="mkksiso $(pkgver lorax), $(pkgver xorriso)"`)
	w.line(`IMAGE_ID=""; BASE_DIGEST="sha256:$WANT"; PUSHED=""`)
	w.result()
	return nil
}

func compression(s Source) string {
	name := s.URL
	if name == "" {
		name = s.Path
	}
	if i := strings.IndexAny(name, "?#"); i >= 0 {
		name = name[:i]
	}
	switch path.Ext(name) {
	case ".xz":
		return "xz"
	case ".gz":
		return "gz"
	case ".bz2":
		return "bz2"
	}
	return ""
}

func (w *script) disk() {
	d := w.r.Spec.Disk
	w.fetch()
	w.line(`DISK="$WORK/disk.qcow2"`)
	w.line(`rm -f "$DISK"`)
	switch compression(w.r.Spec.Source) {
	case "xz":
		w.line(`step "decompressing the source"; xz -dc "$SRC" > "$DISK"`)
	case "gz":
		w.line(`step "decompressing the source"; gzip -dc "$SRC" > "$DISK"`)
	case "bz2":
		w.line(`step "decompressing the source"; bzip2 -dc "$SRC" > "$DISK"`)
	default:
		w.line(`cp "$SRC" "$DISK"`)
	}
	if d.SizeGB > 0 {
		w.line(`step "growing the virtual disk to %dG (the guest's partition grows at first boot, with cloud-init growpart)"`, d.SizeGB)
		w.line(`qemu-img resize "$DISK" %dG`, d.SizeGB)
	}
	// libguestfs boots its own appliance; direct is the backend that needs
	// no libvirt daemon.
	w.line(`export LIBGUESTFS_BACKEND="${LIBGUESTFS_BACKEND:-direct}"`)
	w.line(`args=(-a "$DISK")`)
	if d.Timezone != "" {
		w.line(`args+=(--timezone %s)`, shellQuote(d.Timezone))
	}
	if d.Upgrade {
		w.line(`args+=(--update)`)
	}
	if len(d.Packages) > 0 {
		w.line(`args+=(--install %s)`, shellQuote(strings.Join(d.Packages, ",")))
	}
	if len(d.Files) > 0 {
		w.line(`mkdir -p "$WORK/files"`)
	}
	for n, f := range d.Files {
		local := fmt.Sprintf(`"$WORK/files/%d"`, n)
		w.blob(local, []byte(f.Content))
		mode := f.Permissions
		if mode == "" {
			mode = "0644"
		}
		w.line(`args+=(--mkdir %s --upload %s --chmod %s)`, shellQuote(path.Dir(f.Path)),
			local+`:`+shellQuote(f.Path), shellQuote(mode+":"+f.Path))
		if f.Owner != "" {
			w.line(`args+=(--run-command %s)`, shellQuote("chown "+f.Owner+" "+shellQuote(f.Path)))
		}
	}
	for _, c := range d.Run {
		w.line(`args+=(--run-command %s)`, shellQuote(c))
	}
	if d.SELinuxRelabel {
		w.line(`args+=(--selinux-relabel)`)
	}
	w.line(`step "customising the image with virt-customize"`)
	w.line(`virt-customize "${args[@]}"`)
	// A template must not carry one machine's identity: every machine made
	// from it would share it.
	w.line(`step "removing machine identity (machine-id, SSH host keys, logs)"`)
	w.line(`virt-sysprep -a "$DISK" --operations machine-id,ssh-hostkeys,logfiles,bash-history,tmp-files,package-manager-cache,dhcp-client-state`)
	w.line(`ART="$OUT/$NAME.qcow2"`)
	w.line(`rm -f "$ART" "$ART.part"`)
	w.line(`step "compressing into $ART"`)
	w.line(`qemu-img convert -O qcow2 -c "$DISK" "$ART.part"`)
	w.line(`mv "$ART.part" "$ART"`)
	w.line(`rm -f "$DISK"`)
	w.line(`TOOL="$(pkgver guestfs-tools), $(qemu-img --version | sed -n 1p | cleanv)"`)
	w.line(`IMAGE_ID=""; BASE_DIGEST="sha256:$WANT"; PUSHED=""`)
	w.result()
}

func (w *script) container() error {
	r := w.r
	c := r.Spec.Container
	cf, err := Containerfile(r)
	if err != nil {
		return err
	}
	if c.Builder != "" {
		w.line(`BUILDER=%s`, c.Builder)
	}
	w.line(`CTX="$WORK/context"`)
	w.line(`rm -rf "$CTX"; mkdir -p "$CTX/files"`)
	for n, f := range c.Files {
		w.blob(fmt.Sprintf(`"$CTX/files/%d"`, n), []byte(f.Content))
	}
	w.blob(`"$CTX/Containerfile"`, []byte(cf))
	w.line(`cp "$CTX/Containerfile" "$OUT/$NAME.Containerfile"`)
	w.line(`TAG=%s`, shellQuote(c.Tag))
	w.line(`BASE=%s`, shellQuote(r.Spec.Source.Image))
	w.line(`step "building $TAG with $BUILDER"`)
	w.line(`case "$BUILDER" in`)
	w.line(`  podman) podman build --pull=newer -t "$TAG" -f "$CTX/Containerfile" "$CTX" ;;`)
	w.line(`  buildah) buildah bud --pull -t "$TAG" -f "$CTX/Containerfile" "$CTX" ;;`)
	w.line(`  docker) docker build --pull -t "$TAG" -f "$CTX/Containerfile" "$CTX" ;;`)
	w.line(`esac`)
	w.line(`ART="$OUT/$NAME.tar"`)
	w.line(`rm -f "$ART"`)
	w.line(`step "saving $TAG to $ART"`)
	w.line(`case "$BUILDER" in`)
	w.line(`  podman) podman save --format oci-archive -o "$ART" "$TAG"`)
	w.line(`          IMAGE_ID=$(podman image inspect --format '{{.Id}}' "$TAG" | clean)`)
	w.line(`          BASE_DIGEST=$(podman image inspect --format '{{.Digest}}' "$BASE" 2>/dev/null | clean || true) ;;`)
	w.line(`  buildah) buildah push "$TAG" "oci-archive:$ART"`)
	w.line(`          IMAGE_ID=$(buildah images --noheading --no-trunc --format '{{.ID}}' "$TAG" | sed -n 1p | clean)`)
	w.line(`          BASE_DIGEST="" ;;`)
	w.line(`  docker) docker save -o "$ART" "$TAG"`)
	w.line(`          IMAGE_ID=$(docker image inspect --format '{{.Id}}' "$TAG" | clean)`)
	w.line(`          BASE_DIGEST=$(docker image inspect --format '{{range .RepoDigests}}{{.}} {{end}}' "$BASE" 2>/dev/null | cut -d' ' -f1 | sed 's/.*@//' | clean || true) ;;`)
	w.line(`esac`)
	// A base pinned by digest is known whatever the builder reports.
	if i := strings.Index(r.Spec.Source.Image, "@sha256:"); i >= 0 {
		w.line(`BASE_DIGEST=%s`, r.Spec.Source.Image[i+1:])
	}
	w.line(`PUSHED=""`)
	if c.Push {
		w.line(`step "pushing $TAG"`)
		w.line(`case "$BUILDER" in`)
		w.line(`  podman) podman push --digestfile "$WORK/pushed.digest" "$TAG"; PUSHED=$(clean < "$WORK/pushed.digest") ;;`)
		w.line(`  buildah) buildah push --digestfile "$WORK/pushed.digest" "$TAG"; PUSHED=$(clean < "$WORK/pushed.digest") ;;`)
		w.line(`  docker) PUSHED=$(docker push "$TAG" | sed -n 's/.*digest: \(sha256:[0-9a-f]\{64\}\).*/\1/p' | tail -n1 | clean) ;;`)
		w.line(`esac`)
		w.line(`[ -n "$PUSHED" ] || fail "the registry answered no digest for $TAG"`)
	}
	w.line(`TOOL="$BUILDER $("$BUILDER" --version 2>/dev/null | sed -n 1p | cleanv)"`)
	w.result()
	return nil
}

// result hashes $ART and prints the result line. Every value it prints was
// validated, set by the script, or passed through clean.
func (w *script) result() {
	w.line(`step "hashing $ART"`)
	w.line(`SUM=$(sha256sum < "$ART" | cut -d' ' -f1)`)
	w.line(`SIZE=$(stat -c %%s "$ART")`)
	w.line(`TOOL=$(printf '%%s' "$TOOL" | tr -cd 'A-Za-z0-9._+:~@/, -'); TOOL=${TOOL:0:300}`)
	w.line(`printf '%s{"recipe":"%%s","name":"%%s","format":"%s","artifact":"%%s","sha256":"%%s","size":%%s,"source_digest":"%%s","image_id":"%%s","pushed_digest":"%%s","tool":"%%s"}\n' "$RECIPE" "$NAME" "$ART" "$SUM" "$SIZE" "$BASE_DIGEST" "$IMAGE_ID" "$PUSHED" "$TOOL"`,
		ResultPrefix, w.r.Spec.Format)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// dockerQuote is a Containerfile double-quoted string.
func dockerQuote(s string) string {
	return strconv.Quote(s)
}

func wrap(s string, n int) string {
	if s == "" {
		return ""
	}
	var out []string
	for len(s) > n {
		out = append(out, s[:n])
		s = s[n:]
	}
	return strings.Join(append(out, s), "\n")
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// MaxShellCommand bounds ShellCommand's output: a remote shell receives the
// command as one argument, and Linux caps one argument at 128 KiB.
const MaxShellCommand = 120 * 1024

// ShellCommand wraps a build script into one POSIX sh command that runs it
// with bash: how a script reaches a builder through an agent or SSH, which
// run commands with sh -c. The script travels base64, so sh never parses it.
func ShellCommand(script string) (string, error) {
	var b strings.Builder
	b.WriteString("set -e\n")
	b.WriteString("command -v bash >/dev/null 2>&1 || { echo 'accrete-build: this machine has no bash' >&2; exit 3; }\n")
	b.WriteString("f=$(mktemp \"${TMPDIR:-/tmp}/accrete-build.XXXXXX\")\n")
	b.WriteString("trap 'rm -f \"$f\"' EXIT\n")
	b.WriteString("base64 -d > \"$f\" <<'ACCRETE_SCRIPT'\n")
	b.WriteString(wrap(base64.StdEncoding.EncodeToString([]byte(script)), 76))
	b.WriteString("\nACCRETE_SCRIPT\n")
	b.WriteString("bash \"$f\"\n")
	if b.Len() > MaxShellCommand {
		return "", fmt.Errorf("imagebuild: the build script is %d bytes once wrapped, over %d: embed smaller files", b.Len(), MaxShellCommand)
	}
	return b.String(), nil
}
