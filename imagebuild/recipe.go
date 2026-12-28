// Package imagebuild builds custom images from a recipe: a RHEL-family
// installer ISO with its kickstart embedded, a cloud disk image (qcow2)
// customised offline, or an OCI container image.
//
// A recipe is rendered into one bash script, and that script is the build.
// `accrete build` runs it on the operator's machine; Sybil runs the same
// script on a builder machine it manages. Either way the script:
//
//   - checks the tools it needs are installed, and names every one missing
//     before it touches anything;
//   - downloads the source, and refuses it unless its SHA-256 is the one the
//     recipe pins (an OCI base image is pinned by digest, or its digest is
//     recorded as it was pulled);
//   - builds the image with the distribution's own tools (mkksiso from lorax,
//     virt-customize from guestfs-tools, podman, buildah or docker);
//   - hashes what it made and prints one result line, ResultPrefix followed
//     by JSON, that ParseResult reads.
//
// Nothing here talks to a hypervisor. An image is a file (or a pushed
// container image); delivering it to Proxmox or a registry is a later step.
package imagebuild

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/hazame-hub/accretion/bootstrap"
	"github.com/hazame-hub/accretion/disklayout"
	"github.com/hazame-hub/accretion/sysprofile"
)

// APIVersion and Kind identify a recipe file.
const (
	APIVersion = "accretion/v1alpha1"
	Kind       = "ImageBuild"
)

// The formats a recipe can build.
const (
	FormatISO   = "iso"
	FormatQCOW2 = "qcow2"
	FormatOCI   = "oci"
)

// Recipe is one image to build.
type Recipe struct {
	APIVersion string   `json:"apiVersion" yaml:"apiVersion"`
	Kind       string   `json:"kind" yaml:"kind"`
	Metadata   Metadata `json:"metadata" yaml:"metadata"`
	Spec       Spec     `json:"spec" yaml:"spec"`
}

// Metadata names the recipe. The name is also the artifact's file name.
type Metadata struct {
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// Spec is what to build and from what.
type Spec struct {
	// Format is iso, qcow2 or oci.
	Format string `json:"format" yaml:"format"`
	Source Source `json:"source" yaml:"source"`
	// Exactly the section of Format is set.
	ISO       *ISO       `json:"iso,omitempty" yaml:"iso,omitempty"`
	Disk      *Disk      `json:"disk,omitempty" yaml:"disk,omitempty"`
	Container *Container `json:"container,omitempty" yaml:"container,omitempty"`
}

// Source is what the build starts from.
//
// For iso and qcow2 it is a file: URL, fetched over http(s), and SHA256, the
// hash of the bytes as served (a .xz or .gz is decompressed after the check).
// A file the builder already holds is named by Path instead, and still checked
// against SHA256: a RHEL DVD sits behind a Red Hat login, so it is usually
// downloaded once by hand.
//
// For oci it is Image, a base image reference. A reference pinned by digest
// (name@sha256:...) is the reproducible form; a tag is taken as it is pulled
// and the digest it resolved to is recorded in the result.
type Source struct {
	URL    string `json:"url,omitempty" yaml:"url,omitempty"`
	Path   string `json:"path,omitempty" yaml:"path,omitempty"`
	SHA256 string `json:"sha256,omitempty" yaml:"sha256,omitempty"`
	Image  string `json:"image,omitempty" yaml:"image,omitempty"`
}

// The installer families an iso recipe can remaster.
const (
	// FamilyRedHat is RHEL, Rocky, AlmaLinux, CentOS Stream and Fedora:
	// a kickstart, embedded with mkksiso (lorax).
	FamilyRedHat = "redhat"
	// FamilyDebian is the Debian installer (debian-installer): a preseed.
	FamilyDebian = "debian"
	// FamilyUbuntu is the Ubuntu live server installer (subiquity, 20.04
	// and later): an autoinstall, as a NoCloud seed.
	FamilyUbuntu = "ubuntu"
)

// ISO is an installer ISO remastered to install unattended when it boots,
// BIOS or UEFI, with no boot option typed.
//
// Family says which installer it is (redhat when empty). For redhat the
// answer file is Kickstart verbatim, or rendered from Install; for debian
// (a preseed) and ubuntu (an autoinstall) it is rendered from Install, so one
// install section means the same machine on any of them.
type ISO struct {
	Family    string   `json:"family,omitempty" yaml:"family,omitempty"`
	Kickstart string   `json:"kickstart,omitempty" yaml:"kickstart,omitempty"`
	Install   *Install `json:"install,omitempty" yaml:"install,omitempty"`
	// KernelArgs are added to every boot entry, after inst.ks (for example
	// inst.text or console=ttyS0).
	KernelArgs []string `json:"kernel_args,omitempty" yaml:"kernel_args,omitempty"`
}

// Install is a kickstart accrete writes: one disk, wiped and partitioned
// automatically, the minimal environment plus Packages, root locked, and the
// users and files of the profile.
type Install struct {
	// Disk is the only disk the install touches (sda, vda, nvme0n1). Every
	// other disk is ignored, so an ISO booted on the wrong machine cannot
	// wipe more than that.
	Disk string `json:"disk" yaml:"disk"`
	// Hostname, when empty, is left to DHCP: one ISO, many machines.
	Hostname string `json:"hostname,omitempty" yaml:"hostname,omitempty"`
	// Finish is reboot (the default) or poweroff.
	Finish string `json:"finish,omitempty" yaml:"finish,omitempty"`
	// GuestAgent installs and enables qemu-guest-agent.
	GuestAgent bool `json:"guest_agent,omitempty" yaml:"guest_agent,omitempty"`
	// Partitioning, when set, is how the disks are laid out (package
	// disklayout), Disk being the guest's name for its first disk. Without
	// it, Disk alone is partitioned automatically.
	Partitioning *disklayout.Spec `json:"partitioning,omitempty" yaml:"partitioning,omitempty"`
	// System, when set, is the installed system (package sysprofile, the
	// spec of a SystemProfile): locale, keyboard, packages, users, SSH,
	// services, kernel settings and hardening. The users, packages,
	// timezone and files below are merged into it; a user or file named on
	// both sides is refused.
	System *sysprofile.Spec `json:"system,omitempty" yaml:"system,omitempty"`
	// Profile: users (keys and crypt hashes only), packages, timezone and
	// files. Its run commands are refused: they would run in the installer.
	bootstrap.Profile `json:",inline" yaml:",inline"`
}

// Disk is a cloud image customised offline, with virt-customize: the image
// never boots on a hypervisor during the build, and cloud-init still runs
// on each machine made from it.
type Disk struct {
	// SizeGB grows the virtual disk before it is customised (0: unchanged).
	SizeGB   int      `json:"size_gb,omitempty" yaml:"size_gb,omitempty"`
	Timezone string   `json:"timezone,omitempty" yaml:"timezone,omitempty"`
	Packages []string `json:"packages,omitempty" yaml:"packages,omitempty"`
	// Upgrade updates every installed package first.
	Upgrade bool             `json:"upgrade,omitempty" yaml:"upgrade,omitempty"`
	Files   []bootstrap.File `json:"files,omitempty" yaml:"files,omitempty"`
	// Run are shell commands run inside the image, in order, after the
	// packages and files.
	Run []string `json:"run,omitempty" yaml:"run,omitempty"`
	// SELinuxRelabel relabels the file system at the end. Needed for an
	// SELinux distribution (RHEL family) whenever files changed.
	SELinuxRelabel bool `json:"selinux_relabel,omitempty" yaml:"selinux_relabel,omitempty"`
}

// Container is an OCI image built from Source.Image with a generated
// Containerfile.
type Container struct {
	// Tag names the result (registry/name:tag). Required.
	Tag      string            `json:"tag" yaml:"tag"`
	Packages []string          `json:"packages,omitempty" yaml:"packages,omitempty"`
	Files    []bootstrap.File  `json:"files,omitempty" yaml:"files,omitempty"`
	Run      []string          `json:"run,omitempty" yaml:"run,omitempty"`
	Env      map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	Labels   map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
	User     string            `json:"user,omitempty" yaml:"user,omitempty"`
	WorkDir  string            `json:"workdir,omitempty" yaml:"workdir,omitempty"`
	// Entrypoint and Cmd, exec form.
	Entrypoint []string `json:"entrypoint,omitempty" yaml:"entrypoint,omitempty"`
	Cmd        []string `json:"cmd,omitempty" yaml:"cmd,omitempty"`
	Expose     []int    `json:"expose,omitempty" yaml:"expose,omitempty"`
	// Builder is podman, buildah or docker. Empty: the first installed, in
	// that order; the one used is in the result.
	Builder string `json:"builder,omitempty" yaml:"builder,omitempty"`
	// Push pushes Tag with the builder's own registry login. The digest the
	// registry answered is in the result.
	Push bool `json:"push,omitempty" yaml:"push,omitempty"`
}

var (
	recipeName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	sha256Hex   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	diskName    = regexp.MustCompile(`^[a-z]+[a-z0-9]*$`)
	hostLabel   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	kernelArg   = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.,:/=+@-]*$`)
	packageName = regexp.MustCompile(`^@?\^?[A-Za-z0-9][A-Za-z0-9.+_:-]{0,127}$`)
	timezone    = regexp.MustCompile(`^[A-Za-z_]+(/[A-Za-z0-9_+-]+){0,2}$`)
	// imageRef is a container image reference: [registry[:port]/]path[:tag][@sha256:hex].
	imageRef  = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?(:[0-9]+)?(/[a-z0-9]([a-z0-9._-]*[a-z0-9])?)*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[0-9a-f]{64})?$`)
	envName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	labelName = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?$`)
	userSpec  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(:[A-Za-z0-9_][A-Za-z0-9_.-]*)?$`)
	localPath = regexp.MustCompile(`^/[A-Za-z0-9._/+-]+$`)
)

// Parse reads a recipe from YAML or JSON and validates it.
func Parse(data []byte) (Recipe, error) {
	var r Recipe
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&r); err != nil {
		return Recipe{}, fmt.Errorf("imagebuild: %w", err)
	}
	return r, r.Validate()
}

// ParseJSON reads a recipe as Sybil's API carries it.
func ParseJSON(data []byte) (Recipe, error) {
	var r Recipe
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Recipe{}, fmt.Errorf("imagebuild: %w", err)
	}
	return r, r.Validate()
}

// Validate reports the first thing wrong with the recipe. Anything a script
// would carry is checked here, so the script never quotes a value it did not
// validate.
func (r Recipe) Validate() error {
	if r.APIVersion != APIVersion || r.Kind != Kind {
		return fmt.Errorf("imagebuild: want apiVersion %s and kind %s, got %q %q", APIVersion, Kind, r.APIVersion, r.Kind)
	}
	if !recipeName.MatchString(r.Metadata.Name) {
		return fmt.Errorf("imagebuild: metadata.name %q is not 1 to 64 lower-case letters, digits, dots, dashes or underscores", r.Metadata.Name)
	}
	s := r.Spec
	sections := 0
	for _, set := range []bool{s.ISO != nil, s.Disk != nil, s.Container != nil} {
		if set {
			sections++
		}
	}
	if sections > 1 {
		return errors.New("imagebuild: set only the section of spec.format (iso, disk or container)")
	}
	switch s.Format {
	case FormatISO:
		if err := s.Source.validateFile(); err != nil {
			return err
		}
		if s.ISO == nil {
			return errors.New("imagebuild: an iso build needs spec.iso, with a kickstart or an install")
		}
		return s.ISO.validate()
	case FormatQCOW2:
		if err := s.Source.validateFile(); err != nil {
			return err
		}
		if s.Disk == nil {
			return errors.New("imagebuild: a qcow2 build needs spec.disk")
		}
		return s.Disk.validate()
	case FormatOCI:
		if s.Source.URL != "" || s.Source.Path != "" || s.Source.SHA256 != "" {
			return errors.New("imagebuild: an oci build starts from spec.source.image, not a file")
		}
		if !imageRef.MatchString(s.Source.Image) {
			return fmt.Errorf("imagebuild: spec.source.image %q is not an image reference", s.Source.Image)
		}
		if s.Container == nil {
			return errors.New("imagebuild: an oci build needs spec.container, with at least a tag")
		}
		return s.Container.validate()
	default:
		return fmt.Errorf("imagebuild: spec.format %q is not iso, qcow2 or oci", s.Format)
	}
}

func (s Source) validateFile() error {
	if s.Image != "" {
		return errors.New("imagebuild: spec.source.image is for oci builds; a file build takes url or path")
	}
	if !sha256Hex.MatchString(s.SHA256) {
		return errors.New("imagebuild: spec.source.sha256 must be the 64 lower-case hex digits of the source's SHA-256: nothing unverified is built from")
	}
	switch {
	case s.URL != "" && s.Path != "":
		return errors.New("imagebuild: set spec.source.url or spec.source.path, not both")
	case s.URL != "":
		u, err := url.Parse(s.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return fmt.Errorf("imagebuild: spec.source.url %q is not an http(s) URL without credentials", s.URL)
		}
		if strings.ContainsAny(s.URL, "'\"`$\\ \t\r\n") {
			return fmt.Errorf("imagebuild: spec.source.url %q holds a quote, a space or a backslash", s.URL)
		}
	case s.Path != "":
		if !localPath.MatchString(s.Path) || strings.Contains(s.Path, "/../") || strings.HasSuffix(s.Path, "/..") {
			return fmt.Errorf("imagebuild: spec.source.path %q is not a plain absolute path", s.Path)
		}
	default:
		return errors.New("imagebuild: spec.source needs url or path")
	}
	return nil
}

// family is the recipe's installer family, redhat when unset.
func (i ISO) family() string {
	if i.Family == "" {
		return FamilyRedHat
	}
	return i.Family
}

func (i ISO) validate() error {
	switch i.Family {
	case "", FamilyRedHat:
	case FamilyDebian, FamilyUbuntu:
		if i.Kickstart != "" {
			return fmt.Errorf("imagebuild: spec.iso.kickstart is for the redhat family; a %s install is written from spec.iso.install", i.Family)
		}
		if i.Install == nil {
			return fmt.Errorf("imagebuild: a %s iso needs spec.iso.install", i.Family)
		}
	default:
		return fmt.Errorf("imagebuild: spec.iso.family %q is not redhat, debian or ubuntu", i.Family)
	}
	switch {
	case i.Kickstart != "" && i.Install != nil:
		return errors.New("imagebuild: set spec.iso.kickstart or spec.iso.install, not both")
	case i.Kickstart == "" && i.Install == nil:
		return errors.New("imagebuild: spec.iso needs a kickstart or an install")
	case i.Kickstart != "" && strings.Contains(i.Kickstart, "{{secret."):
		return errors.New("imagebuild: the kickstart holds a {{secret.*}} reference; whoever has the ISO can read it, so it carries public keys and crypt hashes only")
	}
	for n, a := range i.KernelArgs {
		if !kernelArg.MatchString(a) {
			return fmt.Errorf("imagebuild: spec.iso.kernel_args[%d] %q is not a kernel argument", n, a)
		}
		own := []string{"inst.ks=", "inst.stage2="}
		switch i.family() {
		case FamilyDebian:
			own = []string{"preseed/file=", "file=", "auto=", "priority="}
		case FamilyUbuntu:
			own = []string{"autoinstall", "ds="}
		}
		for _, own := range own {
			if strings.HasPrefix(a, own) {
				return fmt.Errorf("imagebuild: spec.iso.kernel_args[%d]: %s is set by the build itself", n, strings.TrimSuffix(own, "="))
			}
		}
		if a == "---" {
			return fmt.Errorf("imagebuild: spec.iso.kernel_args[%d]: --- separates the installer's arguments from the installed system's and is placed by the build", n)
		}
	}
	if i.Install == nil {
		return nil
	}
	in := i.Install
	switch {
	case !diskName.MatchString(in.Disk):
		return fmt.Errorf("imagebuild: spec.iso.install.disk %q is not a device name (sda, vda, nvme0n1)", in.Disk)
	case in.Hostname != "" && !hostLabel.MatchString(in.Hostname):
		return fmt.Errorf("imagebuild: spec.iso.install.hostname %q is not a DNS label", in.Hostname)
	case in.Finish != "" && in.Finish != "reboot" && in.Finish != "poweroff":
		return fmt.Errorf("imagebuild: spec.iso.install.finish %q is not reboot or poweroff", in.Finish)
	case len(in.Run) > 0:
		return errors.New("imagebuild: spec.iso.install.run is not supported: its commands would run in the installer, not on the installed machine; use files")
	}
	if in.Partitioning != nil {
		if err := in.Partitioning.Validate(); err != nil {
			return fmt.Errorf("imagebuild: spec.iso.install.partitioning: %w", err)
		}
		devs, err := in.Partitioning.Devices(in.Disk)
		if err != nil {
			return fmt.Errorf("imagebuild: spec.iso.install.partitioning: %w", err)
		}
		if i.family() == FamilyDebian {
			if _, err := in.Partitioning.Preseed(devs); err != nil {
				return fmt.Errorf("imagebuild: spec.iso.install.partitioning: %w", err)
			}
		}
	}
	if i.family() != FamilyRedHat {
		for n, p := range in.Packages {
			if strings.HasPrefix(p, "@") {
				return fmt.Errorf("imagebuild: spec.iso.install.packages[%d] %q is a kickstart group; a %s install takes package names", n, p, i.family())
			}
		}
	}
	// A kickstart's %packages also takes groups and environments (@group,
	// @^environment), which a cloud-init profile does not.
	if err := packages("spec.iso.install", in.Packages); err != nil {
		return err
	}
	rest := in.Profile
	rest.Packages = nil
	if err := rest.Validate(); err != nil {
		return err
	}
	if in.System != nil {
		if _, err := in.System.ForInstaller(i.family(), in.Profile); err != nil {
			return fmt.Errorf("imagebuild: spec.iso.install.system: %w", err)
		}
	}
	return noSecrets(in.Files)
}

func noSecrets(files []bootstrap.File) error {
	for n, f := range files {
		if strings.Contains(f.Content, "{{secret.") {
			return fmt.Errorf("imagebuild: files[%d] holds a {{secret.*}} reference; an image is readable by everyone who has it", n)
		}
	}
	return nil
}

func (d Disk) validate() error {
	if d.SizeGB < 0 || d.SizeGB > 16384 {
		return fmt.Errorf("imagebuild: spec.disk.size_gb %d is not 0 to 16384", d.SizeGB)
	}
	if d.Timezone != "" && !timezone.MatchString(d.Timezone) {
		return fmt.Errorf("imagebuild: spec.disk.timezone %q is not a timezone", d.Timezone)
	}
	if err := packages("spec.disk", d.Packages); err != nil {
		return err
	}
	if err := (bootstrap.Profile{Files: d.Files}).Validate(); err != nil {
		return err
	}
	if err := commands("spec.disk", d.Run); err != nil {
		return err
	}
	if len(d.Packages) == 0 && len(d.Files) == 0 && len(d.Run) == 0 && !d.Upgrade && d.Timezone == "" && d.SizeGB == 0 {
		return errors.New("imagebuild: spec.disk changes nothing: give it packages, files, run, upgrade, a timezone or a size")
	}
	return noSecrets(d.Files)
}

func (c Container) validate() error {
	if !imageRef.MatchString(c.Tag) || strings.Contains(c.Tag, "@") {
		return fmt.Errorf("imagebuild: spec.container.tag %q is not an image name with a tag", c.Tag)
	}
	switch c.Builder {
	case "", "podman", "buildah", "docker":
	default:
		return fmt.Errorf("imagebuild: spec.container.builder %q is not podman, buildah or docker", c.Builder)
	}
	if err := packages("spec.container", c.Packages); err != nil {
		return err
	}
	if err := (bootstrap.Profile{Files: c.Files}).Validate(); err != nil {
		return err
	}
	if err := commands("spec.container", c.Run); err != nil {
		return err
	}
	for n, cmd := range c.Run {
		if strings.ContainsAny(cmd, "\r\n") {
			return fmt.Errorf("imagebuild: spec.container.run[%d] holds a line break: a Containerfile RUN is one line, so give one command per entry", n)
		}
	}
	for k, v := range c.Env {
		if !envName.MatchString(k) {
			return fmt.Errorf("imagebuild: spec.container.env: %q is not a variable name", k)
		}
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("imagebuild: spec.container.env.%s holds a line break", k)
		}
	}
	for k, v := range c.Labels {
		if !labelName.MatchString(k) {
			return fmt.Errorf("imagebuild: spec.container.labels: %q is not a label name", k)
		}
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("imagebuild: spec.container.labels.%s holds a line break", k)
		}
	}
	if c.User != "" && !userSpec.MatchString(c.User) {
		return fmt.Errorf("imagebuild: spec.container.user %q is not user[:group]", c.User)
	}
	if c.WorkDir != "" && !localPath.MatchString(c.WorkDir) {
		return fmt.Errorf("imagebuild: spec.container.workdir %q is not a plain absolute path", c.WorkDir)
	}
	for _, list := range [][]string{c.Entrypoint, c.Cmd} {
		for _, a := range list {
			if strings.ContainsAny(a, "\r\n") {
				return errors.New("imagebuild: spec.container entrypoint and cmd arguments cannot hold a line break")
			}
		}
	}
	for _, p := range c.Expose {
		if p < 1 || p > 65535 {
			return fmt.Errorf("imagebuild: spec.container.expose: %d is not a port", p)
		}
	}
	return noSecrets(c.Files)
}

func packages(where string, list []string) error {
	for n, p := range list {
		if !packageName.MatchString(p) {
			return fmt.Errorf("imagebuild: %s.packages[%d] %q is not a package name", where, n, p)
		}
	}
	return nil
}

func commands(where string, list []string) error {
	for n, c := range list {
		if strings.TrimSpace(c) == "" {
			return fmt.Errorf("imagebuild: %s.run[%d] is empty", where, n)
		}
		if strings.Contains(c, "{{secret.") {
			return fmt.Errorf("imagebuild: %s.run[%d] holds a {{secret.*}} reference; an image is readable by everyone who has it", where, n)
		}
	}
	return nil
}

// Digest is the SHA-256 of the recipe's canonical JSON: two recipes with the
// same digest render the same script. It names the build's work directory
// and is recorded in the result, so an artifact can be traced to the recipe
// that made it.
func (r Recipe) Digest() string {
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
