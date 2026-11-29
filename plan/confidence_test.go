package plan

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// u2World is the U2 lab proof (2026-11-01): two machines built from
// rocky-9-cloud and accepted, then the token's ACL removed, so the template
// listing comes back empty and the lookup cannot say whether the template is
// there.
func u2World(answer ImageAnswer) (Snapshot, ImageQuery) {
	q := ImageQuery{Name: "rocky-9-cloud", Selector: "template", Params: "node=pve"}
	w := imageWorld(map[ImageQuery]ImageAnswer{q: answer})
	for i := 0; i < 2; i++ {
		a := uuid.New()
		r := realized("web", i, &a)
		r.IntentInputs = map[string]any{
			"hostname": "web-" + string(rune('1'+i)), "integration": labID.String(),
			"template_vmid": "103",
		}
		w.Realizations = append(w.Realizations, r)
		w.Verdicts[a] = AcceptanceAccepted
	}
	return w, q
}

func TestU2ADeniedTemplateListingIsUnknownNeverDrift(t *testing.T) {
	w, _ := u2World(ImageAnswer{
		Confidence: ConfidenceDenied, Reason: Denied("VM.Audit", "/vms"),
		Err: "could not be looked up: " + Denied("VM.Audit", "/vms"),
	})
	p := Build(imageEnv("rocky-9-cloud", nil), w)
	for _, e := range p.Entries {
		if e.Action != ActionUnknown || e.Confidence != ConfidenceDenied {
			t.Fatalf("entry %s/%d = %s (%s); want unknown, denied", e.Resource, e.Index, e.Action, e.Confidence)
		}
		if !strings.Contains(e.Reason, "VM.Audit missing on /vms") || len(e.Diff) > 0 || e.Drift {
			t.Fatalf("entry = %+v; want the missing privilege named and no diff", e)
		}
	}
	all := strings.Join(append(append([]string{}, p.Errors...), p.Warnings...), " ")
	if strings.Contains(all, "there is no template of that name") || strings.Contains(all, "cannot change in place") {
		t.Fatalf("a denied listing must not read as absence or as a change: %v", all)
	}
	if len(p.Gaps) != 1 || p.Gaps[0].Confidence != ConfidenceDenied || p.Gaps[0].Scope != "images:rocky-9-cloud@node=pve" {
		t.Fatalf("gaps = %+v", p.Gaps)
	}
}

// An error with no confidence is what every embedder sent before
// confidence existed: it is read as unknown, and treated the same.
func TestALegacyImageErrorIsUnknown(t *testing.T) {
	w, _ := u2World(ImageAnswer{Err: "could not list them: timeout"})
	p := Build(imageEnv("rocky-9-cloud", nil), w)
	for _, e := range p.Entries {
		if e.Action != ActionUnknown || e.Confidence != ConfidenceUnknown {
			t.Fatalf("entry = %+v", e)
		}
	}
}

// A listing the token could fully see that has no such template is a real
// answer: the plan says so. The machines built from it are not changed for
// a blank input the failed lookup left.
func TestAnObservedMissingTemplateIsSaidButNotADiff(t *testing.T) {
	w, _ := u2World(ImageAnswer{Err: "there is no template of that name (node=pve)", Confidence: ConfidenceObserved})
	p := Build(imageEnv("rocky-9-cloud", nil), w)
	if !strings.Contains(strings.Join(p.Errors, " "), "there is no template of that name") {
		t.Fatalf("errors = %v", p.Errors)
	}
	for _, e := range p.Entries {
		if e.Action != ActionNoOp {
			t.Fatalf("entry = %+v; the machine was built and accepted, a blank input is not a change", e)
		}
	}
	if len(p.Gaps) != 0 {
		t.Fatalf("an observed answer is no gap: %+v", p.Gaps)
	}
}

// For every confidence that cannot be trusted, a machine whose observed
// size could not be read is unknown, whatever the size would have said.
func TestAnUnreadableObservationIsUnknown(t *testing.T) {
	for _, c := range []Confidence{ConfidenceUnknown, ConfidenceDenied} {
		w := observingWorld()
		r := builtMachine(&w, 0, built("web-1", 2048))
		w.Realizations = []Realization{r}
		observedAs(&w, r, map[string]float64{ObservedMemoryMiB: 4096})
		w.Gaps = []Gap{{Scope: ObservedScope(*r.AssetID), Confidence: c, Source: SourceProvider, Reason: Denied("VM.Audit", "/vms/101")}}
		p := Build(manifest(1, map[string]any{"hostname": "web-{{instance.number}}", "memory_mb": 2048}), w)
		e := p.Entries[0]
		if e.Action != ActionUnknown || e.Drift || e.Confidence != c || !strings.Contains(e.Reason, "VM.Audit missing on /vms/101") {
			t.Fatalf("%s: entry = %+v", c, e)
		}
	}
}

// A stale observation still compares, and the line says how old it is.
func TestAStaleObservationComparesAndSaysItsAge(t *testing.T) {
	w := observingWorld()
	r := builtMachine(&w, 0, built("web-1", 2048))
	w.Realizations = []Realization{r}
	observedAs(&w, r, map[string]float64{ObservedMemoryMiB: 4096})
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	w.ReadAt = now
	w.Gaps = []Gap{{Scope: ObservedScope(*r.AssetID), Confidence: ConfidenceStale, Source: SourceAgent,
		Reason: "agent last reported 45m ago", ObservedAt: now.Add(-45 * time.Minute)}}
	p := Build(manifest(1, map[string]any{"hostname": "web-{{instance.number}}", "memory_mb": 2048}), w)
	e := p.Entries[0]
	if e.Action != ActionChange || !e.Drift || e.Confidence != ConfidenceStale || !strings.Contains(e.Reason, "(last seen 45m0s ago)") {
		t.Fatalf("entry = %+v", e)
	}
}

// The read errors a Snapshot has a string for are stated as gaps too, so a
// reader has one list.
func TestErrorStringsAreGaps(t *testing.T) {
	w := world()
	w.CapacityError = "timeout after 10s"
	p := Build(env(web(1)), w)
	if len(p.Gaps) != 1 || p.Gaps[0].Scope != ScopeCapacity || p.Gaps[0].Confidence != ConfidenceUnknown ||
		p.Gaps[0].Reason != "timeout after 10s" {
		t.Fatalf("gaps = %+v", p.Gaps)
	}
	if got := Build(env(web(1)), world()).Gaps; len(got) != 0 {
		t.Fatalf("a plan with nothing unread has no gaps: %+v", got)
	}
}

// The property D5 asks for: any rule that returns change, given one of its
// compared facts replaced by an untrusted gap, never returns change.
func TestNoUntrustedFactEverBecomesAChange(t *testing.T) {
	type tc struct {
		name  string
		build func(c Confidence) Plan
	}
	cases := []tc{
		{"drift", func(c Confidence) Plan {
			w := observingWorld()
			r := builtMachine(&w, 0, built("web-1", 2048))
			w.Realizations = []Realization{r}
			observedAs(&w, r, map[string]float64{ObservedMemoryMiB: 4096})
			if c != "" {
				w.Gaps = []Gap{{Scope: ObservedScope(*r.AssetID), Confidence: c, Reason: "x"}}
			}
			return Build(manifest(1, map[string]any{"hostname": "web-{{instance.number}}", "memory_mb": 2048}), w)
		}},
		{"image input", func(c Confidence) Plan {
			ans := ImageAnswer{Value: float64(104)}
			if c != "" {
				ans = ImageAnswer{Confidence: c, Reason: "x", Err: "x"}
			}
			w, _ := u2World(ans)
			return Build(imageEnv("rocky-9-cloud", nil), w)
		}},
	}
	for _, k := range cases {
		if before := k.build(""); before.Entries[0].Action != ActionChange {
			t.Fatalf("%s: the case must change with every fact observed, got %s", k.name, before.Entries[0].Action)
		}
		for _, c := range []Confidence{ConfidenceUnknown, ConfidenceDenied} {
			for _, e := range k.build(c).Entries {
				if e.Action == ActionChange {
					t.Fatalf("%s with %s: entry = %+v", k.name, c, e)
				}
			}
		}
	}
}
