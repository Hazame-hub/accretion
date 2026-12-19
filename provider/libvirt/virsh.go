package libvirt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/hazame-hub/accretion/provider"
)

// Runner runs one virsh command line against a connection URI and returns
// what it printed. The real one execs virsh; a test hands in its own.
//
// virsh is the transport on purpose: it speaks every libvirt URI, local
// (qemu:///system) or over SSH (qemu+ssh://user@host/system) with the
// operator's own SSH configuration and keys, and needs no library linked
// into accrete. Its arguments go to exec, never through a shell.
type Runner interface {
	Run(ctx context.Context, uri string, args ...string) (stdout []byte, err error)
}

// Virsh is the Runner that execs the virsh binary.
type Virsh struct {
	// Path is the virsh binary; "" finds virsh on PATH.
	Path string
}

// Run implements Runner. The error carries virsh's own message, which names
// the domain, volume or pool and never a credential: libvirt URIs here carry
// no password (the manifest refuses one).
func (v Virsh) Run(ctx context.Context, uri string, args ...string) ([]byte, error) {
	bin := v.Path
	if bin == "" {
		bin = "virsh"
	}
	full := append([]string{"--connect", uri}, args...)
	cmd := exec.CommandContext(ctx, bin, full...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out.Bytes(), &virshError{op: opName(args), msg: strings.TrimSpace(errb.String())}
		}
		return out.Bytes(), fmt.Errorf("virsh %s: %w", opName(args), err)
	}
	return out.Bytes(), nil
}

func opName(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return "?"
}

// virshError is virsh exiting non-zero, with what it wrote on stderr.
type virshError struct {
	op  string
	msg string
}

func (e *virshError) Error() string {
	msg := strings.TrimPrefix(e.msg, "error: ")
	msg = strings.ReplaceAll(msg, "\nerror: ", "; ")
	if msg == "" {
		msg = "failed with no message"
	}
	return "virsh " + e.op + ": " + msg
}

// Is maps the libvirt messages a caller branches on.
func (e *virshError) Is(target error) bool {
	m := strings.ToLower(e.msg)
	switch target {
	case provider.ErrUnauthorized:
		return strings.Contains(m, "authentication failed") || strings.Contains(m, "permission denied (publickey") ||
			strings.Contains(m, "access denied") || strings.Contains(m, "authentication unavailable")
	case errNotFound:
		return strings.Contains(m, "domain not found") || strings.Contains(m, "failed to get domain") ||
			strings.Contains(m, "storage volume not found") || strings.Contains(m, "failed to get vol") ||
			strings.Contains(m, "no storage vol with matching")
	case errLost:
		return strings.Contains(m, "end of file while reading data") || strings.Contains(m, "cannot recv data") ||
			strings.Contains(m, "connection reset") || strings.Contains(m, "broken pipe") || strings.Contains(m, "timed out")
	case errConnect:
		return strings.Contains(m, "failed to connect to the hypervisor")
	case errNotRunning:
		return e.notRunning()
	}
	return false
}

var (
	// errNotFound is a domain or volume that is not there.
	errNotFound = errors.New("not found")
	// errLost is a connection that dropped after the request may have
	// been carried out.
	errLost = errors.New("connection lost")
	// errConnect is a connection that was never made: nothing was sent.
	errConnect = errors.New("could not connect")
)

// Explain says what to check for an error virsh answered with, or "".
func Explain(err error) string {
	switch {
	case errors.Is(err, provider.ErrUnauthorized):
		return "libvirt refused the connection: for qemu+ssh, check that ssh to the host works with your key and that the user is in the libvirt group"
	case errors.Is(err, errConnect):
		return "check the endpoint URI, that libvirtd (or virtqemud) runs on the host, and that virsh -c <endpoint> list works from here"
	}
	var ee *exec.Error
	if errors.As(err, &ee) {
		return "accrete drives libvirt through virsh; install libvirt-clients (Debian, Ubuntu) or libvirt-client (Fedora, RHEL)"
	}
	return ""
}

// unknownAfter wraps an error from a request that went out: a lost
// connection becomes *provider.OutcomeUnknownError, anything else stays a
// plain error whose outcome is known.
func unknownAfter(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errLost) || errors.Is(err, context.DeadlineExceeded) {
		return &provider.OutcomeUnknownError{Op: op, Err: err}
	}
	return err
}
