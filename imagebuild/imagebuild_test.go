package imagebuild

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hazame-hub/accretion/bootstrap"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

const isoInstall = `apiVersion: accretion/v1alpha1
kind: ImageBuild
metadata:
  name: rhel-9-web
spec:
  format: iso
  source:
    path: /srv/iso/rhel-9.6-x86_64-dvd.iso
    sha256: 0000000000000000000000000000000000000000000000000000000000000000
  iso:
    kernel_args: [inst.text, console=ttyS0]
    install:
      disk: vda
      guest_agent: true
      timezone: Europe/Rome
      packages: [nginx, "@container-tools"]
      users:
        - name: ops
          sudo: true
          ssh_keys: ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample ops@lab"]
      files:
        - path: /etc/motd
          content: "Built by accrete\n"
`

const ociRecipe = `apiVersion: accretion/v1alpha1
kind: ImageBuild
metadata:
  name: web
  description: nginx on UBI
spec:
  format: oci
  source:
    image: registry.access.redhat.com/ubi9/ubi:9.6
  container:
    tag: registry.lab:5000/web:1.0
    packages: [nginx]
    env: {APP_ENV: lab}
    labels: {team: ops}
    files:
      - path: /etc/nginx/conf.d/app.conf
        content: "server { listen 8080; }\n"
    run: ["nginx -t"]
    user: nginx
    workdir: /srv
    expose: [8080]
    cmd: [nginx, -g, "daemon off;"]
`

func golden(t *testing.T, name, got string) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs from what was rendered:\n%s", file, got)
	}
}

func TestGoldenKickstartAndContainerfile(t *testing.T) {
	r, err := Parse([]byte(isoInstall))
	if err != nil {
		t.Fatal(err)
	}
	ks, err := Kickstart(r)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "install.ks", ks)
	for _, want := range []string{"ignoredisk --only-use=vda", "network --bootproto=dhcp --device=link --activate\n", "\nreboot\n", "qemu-guest-agent", "@container-tools"} {
		if !strings.Contains(ks, want) {
			t.Errorf("kickstart lacks %q", want)
		}
	}
	o, err := Parse([]byte(ociRecipe))
	if err != nil {
		t.Fatal(err)
	}
	cf, err := Containerfile(o)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "web.Containerfile", cf)
}

func TestValidateRefuses(t *testing.T) {
	base := func() Recipe {
		r, err := Parse([]byte(isoInstall))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	cases := map[string]func(*Recipe){
		"no sha":          func(r *Recipe) { r.Spec.Source.SHA256 = "" },
		"upper sha":       func(r *Recipe) { r.Spec.Source.SHA256 = strings.Repeat("A", 64) },
		"url and path":    func(r *Recipe) { r.Spec.Source.URL = "https://x.example/a.iso" },
		"url with creds":  func(r *Recipe) { r.Spec.Source.Path = ""; r.Spec.Source.URL = "https://u:p@x.example/a.iso" },
		"url with quote":  func(r *Recipe) { r.Spec.Source.Path = ""; r.Spec.Source.URL = "https://x.example/a'.iso" },
		"relative path":   func(r *Recipe) { r.Spec.Source.Path = "rhel.iso" },
		"dotdot path":     func(r *Recipe) { r.Spec.Source.Path = "/srv/../etc/shadow" },
		"bad name":        func(r *Recipe) { r.Metadata.Name = "RHEL 9" },
		"bad disk":        func(r *Recipe) { r.Spec.ISO.Install.Disk = "/dev/sda" },
		"bad finish":      func(r *Recipe) { r.Spec.ISO.Install.Finish = "halt" },
		"install run":     func(r *Recipe) { r.Spec.ISO.Install.Run = []string{"echo"} },
		"both ks":         func(r *Recipe) { r.Spec.ISO.Kickstart = "text\n" },
		"kernel inst.ks":  func(r *Recipe) { r.Spec.ISO.KernelArgs = []string{"inst.ks=hd:x"} },
		"kernel quote":    func(r *Recipe) { r.Spec.ISO.KernelArgs = []string{"a'b"} },
		"secret in file":  func(r *Recipe) { r.Spec.ISO.Install.Files[0].Content = "{{secret.db}}" },
		"clear password":  func(r *Recipe) { r.Spec.ISO.Install.Users[0].PasswordHash = "hunter2" },
		"wrong section":   func(r *Recipe) { r.Spec.Disk = &Disk{Upgrade: true} },
		"unknown format":  func(r *Recipe) { r.Spec.Format = "vmdk" },
		"wrong kind":      func(r *Recipe) { r.Kind = "Environment" },
		"image on a file": func(r *Recipe) { r.Spec.Source.Image = "ubi9" },
	}
	for name, mutate := range cases {
		r := base()
		mutate(&r)
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	o, _ := Parse([]byte(ociRecipe))
	for name, mutate := range map[string]func(*Container){
		"tag with digest": func(c *Container) { c.Tag = "web@sha256:" + strings.Repeat("a", 64) },
		"bad builder":     func(c *Container) { c.Builder = "kaniko" },
		"env name":        func(c *Container) { c.Env = map[string]string{"A B": "x"} },
		"multiline run":   func(c *Container) { c.Run = []string{"a\nb"} },
		"port":            func(c *Container) { c.Expose = []int{0} },
		"workdir":         func(c *Container) { c.WorkDir = "srv" },
	} {
		r := o
		c := *o.Spec.Container
		mutate(&c)
		r.Spec.Container = &c
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	empty := Recipe{APIVersion: APIVersion, Kind: Kind, Metadata: Metadata{Name: "x"}, Spec: Spec{Format: FormatQCOW2,
		Source: Source{URL: "https://x.example/a.qcow2", SHA256: strings.Repeat("a", 64)}, Disk: &Disk{}}}
	if err := empty.Validate(); err == nil {
		t.Error("a disk build that changes nothing was accepted")
	}
}

func TestParseJSONRoundTrip(t *testing.T) {
	r, err := Parse([]byte(isoInstall))
	if err != nil {
		t.Fatal(err)
	}
	b, err := jsonMarshal(r)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseJSON(b)
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if back.Digest() != r.Digest() {
		t.Errorf("digest changed over JSON: %s then %s", r.Digest(), back.Digest())
	}
	if !strings.Contains(string(b), `"users"`) || strings.Contains(string(b), `"Profile"`) {
		t.Errorf("the profile is not inlined in JSON: %s", b)
	}
}

// stubs writes fake builder tools that do what the real ones do to files,
// and log their arguments.
func stubs(t *testing.T, names ...string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	logf := filepath.Join(dir, "calls.log")
	body := map[string]string{
		"mkksiso": `echo "mkksiso $*" >> "$LOG"; in="${@: -2:1}"; out="${@: -1}"; { cat "$in"; echo KS; } > "$out"`,
		"xorriso": `exit 0`,
		"virt-customize": `echo "virt-customize $*" >> "$LOG"
while [ $# -gt 0 ]; do case "$1" in --upload) cp "${2%%:*}" "$LOG.uploaded"; shift;; esac; shift; done`,
		"virt-sysprep": `echo "virt-sysprep $*" >> "$LOG"`,
		"qemu-img": `echo "qemu-img $*" >> "$LOG"
case "$1" in --version) echo "qemu-img version 9.1.0";; convert) cp "${@: -2:1}" "${@: -1}";; esac`,
		"podman": `echo "podman $*" >> "$LOG"
case "$1" in
  build) ;;
  save) echo oci > "$5" ;;
  image) echo "sha256:1111111111111111111111111111111111111111111111111111111111111111" ;;
  push) echo "sha256:2222222222222222222222222222222222222222222222222222222222222222" > "$3" ;;
  --version) echo "podman version 5.4.0" ;;
esac`,
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/usr/bin/env bash\nset -eu\n"+body[n]+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir, logf
}

func run(t *testing.T, script, bin, logf string) (string, int) {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "LOG=" + logf, "ACCRETE_BUILD_ROOT=" + root,
		"NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1", "HOME=" + root}
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), 0
}

func needBash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the build script is bash")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
}

func TestISOBuildRuns(t *testing.T) {
	needBash(t)
	src := filepath.Join(t.TempDir(), "dvd.iso")
	data := []byte("pretend this is a RHEL DVD")
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	r, _ := Parse([]byte(isoInstall))
	r.Spec.Source.Path = src
	r.Spec.Source.SHA256 = sum(data)
	s, err := Script(r)
	if err != nil {
		t.Fatal(err)
	}
	bin, logf := stubs(t, "mkksiso", "xorriso")
	out, code := run(t, s, bin, logf)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	res, err := ParseResult(out, r.Digest())
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	built, err := os.ReadFile(res.Artifact)
	if err != nil {
		t.Fatal(err)
	}
	if res.SHA256 != sum(built) || res.Size != int64(len(built)) || res.Format != "iso" || res.SourceDigest != "sha256:"+sum(data) {
		t.Errorf("result does not describe the artifact: %+v", res)
	}
	calls, _ := os.ReadFile(logf)
	if !strings.Contains(string(calls), "mkksiso --ks ") || !strings.Contains(string(calls), "-c inst.text console=ttyS0 ") {
		t.Errorf("mkksiso was not called with the kickstart and kernel args: %s", calls)
	}
	ks, _ := os.ReadFile(strings.TrimSuffix(res.Artifact, ".iso") + ".ks.cfg")
	want, _ := Kickstart(r)
	if string(ks) != want {
		t.Errorf("the kickstart beside the ISO is not the rendered one:\n%s", ks)
	}

	// The same build with the wrong pin refuses the source and makes nothing.
	r.Spec.Source.SHA256 = strings.Repeat("0", 64)
	s, _ = Script(r)
	out, code = run(t, s, bin, logf)
	if code == 0 || !strings.Contains(out, "the recipe pins") || strings.Contains(out, ResultPrefix) {
		t.Errorf("a source with the wrong SHA-256 was built from (exit %d):\n%s", code, out)
	}
}

func TestMissingToolsAreNamed(t *testing.T) {
	needBash(t)
	r, _ := Parse([]byte(isoInstall))
	s, _ := Script(r)
	bin, logf := stubs(t)
	out, code := run(t, s, bin, logf)
	if code != ExitMissingTools || !strings.Contains(out, "mkksiso (package lorax)") || !strings.Contains(out, "xorriso (package xorriso)") {
		t.Errorf("exit %d, want %d naming mkksiso and xorriso:\n%s", code, ExitMissingTools, out)
	}
}

func TestDiskBuildDownloadsAndCustomises(t *testing.T) {
	needBash(t)
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	image := []byte("pretend qcow2")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(image) }))
	defer srv.Close()
	r := Recipe{APIVersion: APIVersion, Kind: Kind, Metadata: Metadata{Name: "rocky-9-base"}, Spec: Spec{
		Format: FormatQCOW2,
		Source: Source{URL: srv.URL + "/Rocky-9-GenericCloud.qcow2", SHA256: sum(image)},
		Disk: &Disk{SizeGB: 20, Timezone: "Europe/Rome", Packages: []string{"qemu-guest-agent", "tmux"}, Upgrade: true,
			Files:          []bootstrap.File{{Path: "/etc/sybil/role", Content: "web's\n", Permissions: "0600", Owner: "root:root"}},
			Run:            []string{"systemctl enable qemu-guest-agent"},
			SELinuxRelabel: true},
	}}
	s, err := Script(r)
	if err != nil {
		t.Fatal(err)
	}
	bin, logf := stubs(t, "virt-customize", "virt-sysprep", "qemu-img")
	out, code := run(t, s, bin, logf)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	res, err := ParseResult(out, r.Digest())
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if res.Format != "qcow2" || !strings.HasSuffix(res.Artifact, "/rocky-9-base.qcow2") || !strings.Contains(res.Tool, "qemu-img version 9.1.0") {
		t.Errorf("result: %+v", res)
	}
	calls, _ := os.ReadFile(logf)
	for _, want := range []string{"qemu-img resize", " 20G", "--timezone Europe/Rome", "--update", "--install qemu-guest-agent,tmux",
		"--mkdir /etc/sybil", ":/etc/sybil/role", "--chmod 0600:/etc/sybil/role", "chown root:root '/etc/sybil/role'",
		"--run-command systemctl enable qemu-guest-agent", "--selinux-relabel", "virt-sysprep -a", "machine-id,ssh-hostkeys", "qemu-img convert -O qcow2 -c"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("the tools were not called with %q:\n%s", want, calls)
		}
	}
	if up, _ := os.ReadFile(logf + ".uploaded"); string(up) != "web's\n" {
		t.Errorf("the uploaded file holds %q", up)
	}
}

func TestOCIBuildPushes(t *testing.T) {
	needBash(t)
	r, _ := Parse([]byte(ociRecipe))
	r.Spec.Container.Push = true
	r.Spec.Container.Builder = "podman"
	s, err := Script(r)
	if err != nil {
		t.Fatal(err)
	}
	bin, logf := stubs(t, "podman")
	out, code := run(t, s, bin, logf)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	res, err := ParseResult(out, r.Digest())
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if res.ImageID != "sha256:"+strings.Repeat("1", 64) || res.PushedDigest != "sha256:"+strings.Repeat("2", 64) || !strings.HasPrefix(res.Tool, "podman podman version 5.4.0") {
		t.Errorf("result: %+v", res)
	}
	calls, _ := os.ReadFile(logf)
	if !strings.Contains(string(calls), "podman build --pull=newer -t registry.lab:5000/web:1.0 -f ") || !strings.Contains(string(calls), "podman save --format oci-archive") {
		t.Errorf("podman calls:\n%s", calls)
	}
}

func TestParseResultRefuses(t *testing.T) {
	good := ResultPrefix + `{"recipe":"r","name":"n","format":"iso","artifact":"/a","sha256":"` + strings.Repeat("a", 64) + `","size":3,"source_digest":"","image_id":"","pushed_digest":"","tool":""}`
	if _, err := ParseResult("log\n"+good+"\n", "r"); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseResult(good, "other"); err == nil {
		t.Error("another recipe's result was taken")
	}
	if _, err := ParseResult("==> building\n", ""); err != ErrNoResult {
		t.Errorf("got %v, want ErrNoResult", err)
	}
	if _, err := ParseResult(strings.Replace(good, `"size":3`, `"size":0`, 1), ""); err == nil {
		t.Error("an empty artifact was taken")
	}
}

func jsonMarshal(r Recipe) ([]byte, error) { return json.Marshal(r) }

func TestExamplesParse(t *testing.T) {
	files, _ := filepath.Glob("../examples/images/*.yaml")
	if len(files) == 0 {
		t.Fatal("no examples")
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Parse(data)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if _, err := Script(r); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

func TestShellCommandRunsUnderSh(t *testing.T) {
	needBash(t)
	r, _ := Parse([]byte(ociRecipe))
	r.Spec.Container.Builder = "podman"
	s, _ := Script(r)
	cmd, err := ShellCommand(s)
	if err != nil {
		t.Fatal(err)
	}
	bin, logf := stubs(t, "podman")
	root := t.TempDir()
	c := exec.Command("sh", "-c", cmd)
	c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "LOG=" + logf, "ACCRETE_BUILD_ROOT=" + root, "HOME=" + root, "TMPDIR=" + root}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := ParseResult(string(out), r.Digest()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "accrete-build.*")); len(left) != 0 {
		t.Errorf("the script file was left behind: %v", left)
	}
	// A failing build keeps its exit status through the wrapper.
	bad, _ := ShellCommand("exit 7\n")
	if err := exec.Command("sh", "-c", bad).Run(); err == nil || err.(*exec.ExitError).ExitCode() != 7 {
		t.Errorf("exit status lost: %v", err)
	}
	if _, err := ShellCommand(strings.Repeat("x", MaxShellCommand)); err == nil {
		t.Error("an oversized script was wrapped")
	}
}
