// Command accrete plans and applies an accretion/v1alpha1 Environment
// manifest against a local state file and what the provider it names reports
// now.
//
//	accrete plan    -f env.yaml [--state accrete.state.json] [-o text|json] [--detailed-exitcode]
//	accrete apply   -f env.yaml [--state accrete.state.json] [--auto-approve] [--forget-gone] [--replace web/0]
//	accrete destroy -f env.yaml [--state accrete.state.json] [--auto-approve] [--forget-gone]
//	accrete permissions -f env.yaml [-o text|json] [--offline] [--role NAME]
//	accrete init --from-cluster --provider TYPE --endpoint URL --token-env VAR [...]
//	accrete verify --terraform-state PATH (-f env.yaml | --provider TYPE ...) [...]
//
// plan reads and never writes: it sends the provider GET requests only, no
// machine is changed, and the state file is not rewritten. The plan comes
// from the planner Sybil Continuum's API uses, so a line that is unknown
// there is unknown here, and a machine the provider does not confirm is
// unknown here even when its record alone would say no-op.
//
// apply and destroy print the same plan, ask before doing anything, and act
// on its lines one machine at a time, writing the state after every step so
// an interrupted run resumes where it stopped. See apply.go.
//
// permissions prints the one role the token needs to apply the manifest and
// the paths to grant it on, and checks the token against them. See
// permissions.go.
//
// The token comes from the file or environment variable the manifest's
// spec.provider names. It is never printed, logged or written anywhere.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	envmanifest "github.com/hazame-hub/accretion/manifest"
	"github.com/hazame-hub/accretion/plan"
	"github.com/hazame-hub/accretion/provider"
	"github.com/hazame-hub/accretion/provider/all"
)

const usage = `accrete plans and applies an Environment manifest.

Usage:
  accrete plan    -f env.yaml [--state FILE] [--terraform-state PATH] [-o text|json] [--offline] [--detailed-exitcode]
  accrete apply   -f env.yaml [--state FILE] [--terraform-state PATH] [--auto-approve] [--forget-gone] [--replace RES/N]
  accrete destroy -f env.yaml [--state FILE] [--terraform-state PATH] [--auto-approve] [--forget-gone]
  accrete permissions -f env.yaml [-o text|json] [--offline] [--role NAME]
  accrete init --from-cluster --provider TYPE --endpoint URL --token-env VAR [...]
  accrete verify --terraform-state PATH (-f env.yaml | --provider TYPE --endpoint URL --token-env VAR) [...]
  accrete import --from-terraform STATE --provider TYPE --endpoint URL --token-env VAR [...]
  accrete export (--terraform | --retire --terraform-state PATH) -f env.yaml [...]
  accrete image fedora-coreos [--stream stable] [--storage local]
  accrete build  -f image.yaml [--out DIR] [--script]
  accrete layout check|render -f layout.yaml [--target T] [--as FILE]
  accrete bundle -f install.yaml [-o DIR]
  accrete pxe    -f install.yaml [-o DIR]
  accrete profile render -f profile.yaml --target kickstart|preseed|autoinstall|cloud-init|terraform [-o DIR]

The manifest is apiVersion accretion/v1alpha1. Its spec.provider names the
provider (proxmox or libvirt), its endpoint, and the file (token_file) or
environment variable (token_env) holding the API token. A libvirt endpoint
is a URI (qemu:///system, qemu+ssh://user@host/system) and takes no token. --state defaults to accrete.state.json
beside the manifest; a missing state means nothing is built yet.

plan changes nothing. apply builds what the plan says to create, resumes
what an interrupted apply left half-built, removes what the manifest no
longer declares and powers machines as declared. destroy removes every
machine the state records for the environment. Both print the plan and ask
for "yes" first, unless --auto-approve. A recorded machine the provider no
longer lists keeps its record (the token may just not see it) unless
--forget-gone.

apply --replace web/0 deletes that declared machine and builds it again from
the manifest: how to change what cannot change in place (another template,
image or installer), or to rebuild a machine that was removed by hand. Only
a machine accrete can prove it built is deleted; one the provider lists
nothing for is rebuilt only after a complete listing showed it gone.

--terraform-state names a Terraform state (terraform show -json output, or
a terraform.tfstate) whose machines accrete leaves alone: a line that would
act on one of them, or create a machine of the same name, is an error, so
apply and destroy refuse the plan. Each machine has one owner.

permissions prints the role the token needs to apply the manifest, the
paths to grant it on and how, and checks what the token has there now
(GET requests only; --offline checks nothing).

image fedora-coreos prints the inputs that pin image-proxmox-vm to the
current Fedora CoreOS image; apply fetches and uploads it itself.

build makes a custom image from an ImageBuild recipe on this machine: a
RHEL-family installer ISO with its kickstart embedded, a customised qcow2
cloud image, or an OCI container image (accrete build -h).

init --from-cluster writes a manifest and a state for the machines the
provider already runs, then plans them (accrete init -h).

verify checks a Terraform state against what the provider reports, resource
by resource, and lists the machines the state does not record (accrete
verify -h). GET requests only; it writes no state of either tool.

import --from-terraform adopts machines Terraform owns and writes the
removed blocks for Terraform to forget them (accrete import -h); export
writes import blocks for Terraform to take machines over, then --retire
drops accrete's records (accrete export -h). Neither edits a Terraform state.
profile reads a SystemProfile (locale, packages, users, SSH, services,
hardening) and writes it for an installer or cloud-init, contacting nothing
(accrete profile -h).
bundle and pxe read a NetworkInstall file, not an Environment manifest, and
contact nothing. bundle writes one kickstart for many machines, each picking
its own profile by UUID, serial or MAC. pxe writes an iPXE gate, that
kickstart and a proxy-DHCP config for network installs (accrete pxe -h).

Exit status: 0 done (or nothing to do), 1 the plan has errors, the run was
declined, or a machine failed or was not done, 2 accrete could not plan or
start (bad flags, bad manifest or state, no token or a refused one, a state
locked by another run). permissions exits 1 when the token lacks a required
privilege and 3 when some could not be checked.
`

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) > 0 && args[0] == "export" {
		return runExport(args[1:], stdout, stderr, getenv, stdin)
	}
	if len(args) > 0 && args[0] == "import" {
		return runInit(ctx, args[1:], stdin, stdout, stderr, getenv)
	}
	if len(args) > 0 && args[0] == "init" {
		return runInit(ctx, args[1:], stdin, stdout, stderr, getenv)
	}
	if len(args) > 0 && args[0] == "verify" {
		return runVerify(ctx, args[1:], stdin, stdout, stderr, getenv)
	}
	if len(args) > 0 && args[0] == "image" {
		return runImage(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "build" {
		return runBuild(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "layout" {
		return runLayout(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "bundle" {
		return runBundle(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "profile" {
		return runProfile(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "pxe" {
		return runPXE(args[1:], stdout, stderr)
	}
	if len(args) == 0 || (args[0] != "plan" && args[0] != "apply" && args[0] != "destroy" && args[0] != "permissions") {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd := args[0]
	writes := cmd == "apply" || cmd == "destroy"
	fs := flag.NewFlagSet("accrete "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("f", "", "the Environment manifest (YAML)")
	statePath := fs.String("state", "", "the state file (default: accrete.state.json beside the manifest)")
	output, offline, autoApprove, forgetGone, role := new(string), new(bool), new(bool), new(bool), new(string)
	detailed := new(bool)
	defaultTimeout := 2 * time.Minute
	if writes {
		autoApprove = fs.Bool("auto-approve", false, "do not ask before acting")
		forgetGone = fs.Bool("forget-gone", false, "retire the records of machines to delete that the provider no longer lists")
		defaultTimeout = time.Hour
	} else {
		output = fs.String("o", "text", "output: text or json")
		offline = fs.Bool("offline", false, "do not contact the provider; recorded machines plan as unknown")
		if cmd == "plan" {
			detailed = fs.Bool("detailed-exitcode", false, "exit 0 when nothing differs, 3 when a line would create, change or delete, 4 when a line is unknown")
		}
	}
	if cmd == "permissions" {
		role = fs.String("role", "", "the role's name (default: accrete- and the environment's name)")
	}
	var replace []string
	if cmd == "apply" {
		fs.Func("replace", "delete this declared machine (resource/index, e.g. web/0) and build it again; repeat for more", func(v string) error {
			for _, n := range strings.Split(v, ",") {
				if n = strings.TrimSpace(n); n != "" {
					replace = append(replace, n)
				}
			}
			return nil
		})
	}
	tfState := new(string)
	if cmd != "permissions" {
		tfState = fs.String("terraform-state", "", "a Terraform state whose machines accrete must leave alone (terraform show -json output or terraform.tfstate)")
	}
	timeout := fs.Duration("timeout", defaultTimeout, "how long the whole command may take")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *file == "" || fs.NArg() > 0 || (!writes && *output != "text" && *output != "json") || (writes && *tfState == "-") {
		fmt.Fprint(stderr, usage)
		return 2
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "accrete: "+format+"\n", a...)
		return 2
	}

	src, err := os.ReadFile(*file)
	if err != nil {
		return fail("%v", err)
	}
	env, err := envmanifest.ParseStandalone(src)
	if err != nil {
		return fail("%s: %v", *file, err)
	}
	ref := env.Spec.Provider
	driver, ok := all.Lookup(ref.Type)
	if !ok {
		types := all.Types()
		sort.Strings(types)
		return fail("%s: accrete knows no provider of type %q; it knows %s", *file, ref.Type, strings.Join(types, ", "))
	}
	dir := filepath.Dir(*file)
	if *statePath == "" {
		*statePath = filepath.Join(dir, "accrete.state.json")
	}
	if cmd == "permissions" {
		return permissions(ctx, env, driver, dir, *offline, *output, *role, *timeout, stdout, stderr, getenv)
	}
	var owners *terraformOwners
	if *tfState != "" {
		if owners, err = loadOwners(*tfState, stdin, driver); err != nil {
			return fail("%v", err)
		}
	}
	if writes {
		lock, err := lockState(*statePath, func(msg string) { fmt.Fprintf(stderr, "accrete: %s\n", msg) })
		if err != nil {
			return fail("%v", err)
		}
		defer lock.release()
	}
	state, err := loadState(*statePath)
	if err != nil {
		return fail("state: %v", err)
	}

	// destroy plans the environment as if it declared no machines: every
	// recorded one is then a delete line, under the same guards.
	planned := env
	if cmd == "destroy" {
		planned.Spec.Resources, planned.Spec.Networks = nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	world := &fileWorld{ctx: ctx, state: state, env: planned, blueprints: driver.Blueprints(), explain: driver.Explain, now: time.Now}
	var session provider.Session
	if *offline {
		world.notAsked = "--offline"
	} else {
		var err error
		session, err = connect(ctx, ref, dir, driver, getenv, stderr)
		if err != nil {
			return fail("%s: %v", *file, err)
		}
		defer session.Close()
		world.session = session
	}

	p := plan.Build(planned, world)
	world.confirm(&p)
	world.attribute(&p)
	owners.check(&p)
	checkAddresses(&p)
	if owners != nil {
		world.Notes = append(world.Notes, owners.summary())
	}
	if cmd == "destroy" {
		// The planner says why from the manifest's side; destroy plans as if
		// it declared nothing, so say what destroy is doing instead.
		for i := range p.Entries {
			if p.Entries[i].Action == plan.ActionDelete {
				p.Entries[i].Reason = "destroy removes every machine this state records"
			}
		}
	}
	// A refused credential is a configuration error, not a plan whose
	// machines are all unknown: nothing read after it is evidence.
	if world.Refused != nil {
		return fail("%s: spec.provider: %s", *file, world.why(world.Refused))
	}
	if !writes {
		code := emit(stdout, *output, p, world.Notes)
		if code == 0 && *detailed {
			code = drift(p)
		}
		return code
	}
	a := &applier{
		ctx: ctx, in: stdin, out: stdout, cmd: cmd, autoApprove: *autoApprove,
		statePath: *statePath, state: state, env: env, session: session,
		provider: ProviderID(*ref), blueprints: driver.Blueprints(), recipe: driver.Recipe, explain: driver.Explain,
		getenv: getenv,
	}
	a.gone, a.forgetGone, a.absent = world.GoneDeletes, *forgetGone, world.Absent
	for _, n := range replace {
		if a.replace == nil {
			a.replace = map[string]bool{}
		}
		a.replace[n] = true
	}
	return a.run(p, world.Notes)
}

// connect opens a session with the provider the manifest names, with the
// token its spec.provider points at. The token is never printed.
func connect(ctx context.Context, ref *envmanifest.ProviderRef, dir string, driver all.Driver, getenv func(string) string, stderr io.Writer) (provider.Session, error) {
	token, err := ref.Token(dir, getenv, stderr)
	if err != nil {
		return nil, err
	}
	if driver.CheckToken != nil {
		if err := driver.CheckToken(token); err != nil {
			return nil, fmt.Errorf("spec.provider: %w", err)
		}
	}
	session, err := driver.Provider.Connect(ctx, provider.Config{
		Endpoint: ref.Endpoint, Params: map[string]any{"api_token": token}, VerifyTLS: ref.VerifyTLS,
	})
	if err != nil {
		return nil, fmt.Errorf("spec.provider: %w", err)
	}
	return session, nil
}

// apiPlan is the API's plan answer for one Environment: the plan, its summary
// and whether it is valid.
type apiPlan struct {
	plan.Plan
	Summary string `json:"summary"`
	OK      bool   `json:"ok"`
	// Notes are accrete's own: what it could not read. The API has no such
	// field, and a client that does not know it ignores it.
	Notes []string `json:"notes,omitempty"`
}

func emit(w io.Writer, output string, p plan.Plan, notes []string) int {
	out := apiPlan{Plan: p, Summary: p.Summary(), OK: p.OK(), Notes: notes}
	if output == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return 2
		}
	} else {
		printPlan(w, out)
	}
	if !out.OK {
		return 1
	}
	return 0
}

// drift is plan --detailed-exitcode's answer for a plan without errors: 0
// when every line is no-op, 4 when any line is unknown (the evidence cannot
// say, which is not "nothing differs"), else 3.
func drift(p plan.Plan) int {
	actions := []plan.Action{}
	for _, e := range p.Entries {
		actions = append(actions, e.Action)
	}
	for _, n := range p.Networks {
		actions = append(actions, n.Action)
	}
	for _, f := range p.Firewalls {
		actions = append(actions, f.Action)
	}
	code := 0
	for _, a := range actions {
		switch a {
		case plan.ActionNoOp:
		case plan.ActionUnknown:
			return 4
		default:
			code = 3
		}
	}
	return code
}

// printPlan prints one instance per line with its reason, the networks and
// firewalls, then what is wrong, what was not assessed and what to weigh.
// The layout follows `sybil env plan`. Limits are printed every time on
// purpose: a no-op that silently skipped comparing is the line somebody acts
// on.
func printPlan(w io.Writer, p apiPlan) {
	fmt.Fprintf(w, "Environment/%s\n", p.Environment)
	for _, e := range p.Entries {
		line := fmt.Sprintf("  %-8s %s/%d", e.Action, e.Resource, e.Index)
		if e.ResourceRefID != "" {
			line += "  (" + e.ResourceRefID + ")"
		}
		if e.Reason != "" {
			line += "  " + e.Reason
		}
		fmt.Fprintln(w, line)
		for _, d := range e.Diff {
			from := show(d.From)
			if d.Pending {
				from += " (pending, at next restart)"
			}
			_, _ = fmt.Fprintf(w, "             %s: %s -> %s\n", d.Input, from, show(d.To))
		}
		if c := e.ChangedBy; c != nil {
			if c.By != "" {
				_, _ = fmt.Fprintf(w, "             changed by %s at %s (%s)\n", c.By, c.At.Format(time.RFC3339), c.What)
			} else {
				_, _ = fmt.Fprintf(w, "             changed by: unknown, %s\n", c.Unknown)
			}
		}
		if e.Apply != "" {
			fmt.Fprintf(w, "             apply: %s (%s)\n", e.Apply, e.LifecycleBlueprint)
		} else if e.Blocked != "" {
			fmt.Fprintf(w, "             apply does nothing: %s\n", e.Blocked)
		}
		if pl := e.Placement; pl != nil {
			fmt.Fprintf(w, "             node: %s  %s\n", pl.Node, pl.Reason)
		}
	}
	for _, n := range p.Networks {
		line := fmt.Sprintf("  %-8s network %s", n.Action, n.Name)
		if n.Reason != "" {
			line += "  " + n.Reason
		}
		fmt.Fprintln(w, line)
	}
	for _, f := range p.Firewalls {
		line := fmt.Sprintf("  %-8s firewall %s/%d", f.Action, f.Resource, f.Index)
		if f.Reason != "" {
			line += "  " + f.Reason
		}
		fmt.Fprintln(w, line)
	}
	for _, msg := range p.Errors {
		fmt.Fprintf(w, "  error: %s\n", msg)
	}
	for _, msg := range p.Warnings {
		fmt.Fprintf(w, "  warning: %s\n", msg)
	}
	for _, msg := range p.Limits {
		fmt.Fprintf(w, "  note: %s\n", msg)
	}
	// What could not be read, with where it was to come from: a line that
	// needed it is unknown, and this says why in one place.
	for _, g := range p.Gaps {
		src := ""
		if g.Source != "" {
			src = " from " + g.Source
		}
		_, _ = fmt.Fprintf(w, "  %s: %s%s: %s\n", g.Confidence, g.Scope, src, g.Reason)
	}
	for _, msg := range p.Notes {
		fmt.Fprintf(w, "  accrete: %s\n", msg)
	}
	fmt.Fprintf(w, "  %s\n", p.Summary)
}

func show(v any) string {
	if v == nil {
		return "(unset)"
	}
	return fmt.Sprint(v)
}
