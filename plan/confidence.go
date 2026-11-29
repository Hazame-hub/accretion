package plan

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Where a fact comes from, and how far it can be trusted.
//
// A fact the planner compares was read from somewhere: the provider's API, a
// machine's agent, the embedder's own records. A read that failed, or one the
// provider answered while hiding part of the answer, is not a fact. Comparing
// it anyway is how a missing template became four machines "drifted ...
// template_vmid cannot change in place" in the U2 lab proof (2026-11-01): the
// template list came back empty because the token could not see it, the
// empty list was read as "no template of that name", and the blank input it
// left was compared against what each machine was built from.
//
// So a fact carries a Confidence, and the planner has one rule for the ones
// that are not observed: they never become a difference.

// Confidence is how far a fact can be trusted. See the constants.
type Confidence string

const (
	// ConfidenceObserved: read now, and complete. The zero value of every
	// field that has no Confidence of its own means this.
	ConfidenceObserved Confidence = "observed"
	// ConfidenceStale: read, but longer ago than its freshness bound. It is
	// still compared, and the line says how old it is.
	ConfidenceStale Confidence = "stale"
	// ConfidenceUnknown: the source did not answer (an error, a timeout, a
	// read the embedder does not make).
	ConfidenceUnknown Confidence = "unknown"
	// ConfidenceDenied: the source answered, but the credential may not see
	// all of it. What is absent from such an answer is not absent.
	ConfidenceDenied Confidence = "denied"
)

// Trusted reports whether a fact of this confidence may be compared:
// observed (or unset) and stale may, unknown and denied may not.
func (c Confidence) Trusted() bool {
	return c == "" || c == ConfidenceObserved || c == ConfidenceStale
}

// Sources a fact may name. An embedder may use others; these are the ones
// the planner and accrete write.
const (
	SourceProvider = "provider"
	SourceAgent    = "agent"
	SourceSSH      = "ssh"
	SourceRecord   = "record"
	SourceAccrete  = "accrete"
)

// Gap is one fact, or one family of facts, the snapshot does not hold as
// observed. Scope says which:
//
//	"sdn", "capacity", "unmanaged", "network_access"   one read each
//	"images:<name>@<params>"                            one image lookup
//	"observed:<asset id>"                               one machine's size and power
//	"firewall:<realization id>"                         one machine's firewall
//
// A Gap is never observed: a fact that was read completely has none.
type Gap struct {
	Scope      string     `json:"scope"`
	Confidence Confidence `json:"confidence"`
	// Source is where the fact was to come from (Source* or the embedder's
	// own name for it).
	Source string `json:"source,omitempty"`
	// Reason names what failed; for denied, the privilege and the path.
	Reason string `json:"reason"`
	// ObservedAt is when the fact was last read, zero when it never was.
	ObservedAt time.Time `json:"observed_at,omitempty"`
}

// Scopes of the reads a Snapshot has one error string for.
const (
	ScopeSDN           = "sdn"
	ScopeCapacity      = "capacity"
	ScopeUnmanaged     = "unmanaged"
	ScopeNetworkAccess = "network_access"
)

// ObservedScope is the Gap scope of one machine's observed size and power.
func ObservedScope(asset uuid.UUID) string { return "observed:" + asset.String() }

// ImageScope is the Gap scope of one image lookup.
func ImageScope(q ImageQuery) string {
	s := "images:" + q.Name
	if q.Params != "" {
		s += "@" + q.Params
	}
	return s
}

// Denied is the Reason of a denied fact: the privilege the credential lacks
// and the path it lacks it on, the way the planner and Prism spell it.
func Denied(privilege, path string) string {
	return privilege + " missing on " + path
}

// gap is the snapshot's gap for scope, if it has one.
func (s Snapshot) gap(scope string) (Gap, bool) {
	for _, g := range s.Gaps {
		if g.Scope == scope {
			return g, true
		}
	}
	return Gap{}, false
}

// Confidence of an image answer: its own when set, unknown when it carries
// an error and nothing else, observed otherwise. An error with observed
// confidence is a real answer ("there is no template of that name" from a
// listing the credential could fully see).
func (a ImageAnswer) Trust() Confidence {
	switch {
	case a.Confidence != "":
		return a.Confidence
	case a.Err != "":
		return ConfidenceUnknown
	default:
		return ConfidenceObserved
	}
}

// Why is the answer's reason: Reason when set, else Err.
func (a ImageAnswer) Why() string {
	if a.Reason != "" {
		return a.Reason
	}
	return a.Err
}

// UnresolvedImage is the reason a realized instance plans as unknown when
// its image could not be looked up.
func UnresolvedImage(name, reason string) string {
	return fmt.Sprintf("image %q could not be looked up: %s; nothing is compared until it can be", name, reason)
}

// planGaps is every gap a plan states: the snapshot's own, plus one for each
// read that has only an error string and no gap, and one for each image
// answer that is not observed. Sorted by scope, so a plan reads the same
// every time.
func planGaps(world Snapshot) []Gap {
	seen := map[string]bool{}
	out := []Gap{}
	add := func(g Gap) {
		if seen[g.Scope] {
			return
		}
		seen[g.Scope] = true
		out = append(out, g)
	}
	for _, g := range world.Gaps {
		if g.Confidence == ConfidenceObserved || g.Confidence == "" {
			continue
		}
		add(g)
	}
	legacy := []struct{ scope, err string }{
		{ScopeSDN, world.SDNError},
		{ScopeCapacity, world.CapacityError},
		{ScopeUnmanaged, world.UnmanagedError},
		{ScopeNetworkAccess, world.NetworkAccessError},
	}
	for _, l := range legacy {
		if l.err != "" {
			add(Gap{Scope: l.scope, Confidence: ConfidenceUnknown, Source: SourceProvider, Reason: l.err})
		}
	}
	for q, a := range world.Images {
		if c := a.Trust(); !c.Trusted() {
			add(Gap{Scope: ImageScope(q), Confidence: c, Source: SourceProvider, Reason: a.Why()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Scope < out[j].Scope })
	return out
}

// ageNote is " (last seen <age> ago)" for a stale fact, measured from the
// snapshot's ReadAt, or " (last seen <time>)" when the snapshot has none.
func ageNote(g Gap, world Snapshot) string {
	if g.ObservedAt.IsZero() {
		return " (stale: " + strings.TrimSpace(g.Reason) + ")"
	}
	if world.ReadAt.IsZero() {
		return " (last seen " + g.ObservedAt.UTC().Format(time.RFC3339) + ")"
	}
	age := world.ReadAt.Sub(g.ObservedAt).Round(time.Minute)
	if age < time.Minute {
		age = world.ReadAt.Sub(g.ObservedAt).Round(time.Second)
	}
	return " (last seen " + age.String() + " ago)"
}

// untrustedFact is the first fact a realized instance's line would compare
// that is unknown or denied, with the line's reason: its image, when the
// lookup could not say, then its observed size and power. ok is false when
// every fact it compares can be trusted.
func untrustedFact(in Instance, e Entry, world Snapshot) (Gap, bool) {
	if in.ImageInput != "" && !in.ImageGap.Confidence.Trusted() {
		name := imageName(in)
		g := in.ImageGap
		g.Reason = UnresolvedImage(name, in.ImageGap.Reason)
		return g, true
	}
	if e.AssetID != nil {
		if g, ok := world.gap(ObservedScope(*e.AssetID)); ok && !g.Confidence.Trusted() {
			g.Reason = "this machine's size and power could not be read: " + g.Reason +
				"; nothing confirms it is still as declared"
			return g, true
		}
	}
	return Gap{}, false
}

// staleFact is the stale observation a line compared, if it compared one.
func staleFact(e Entry, world Snapshot) (Gap, bool) {
	if e.AssetID == nil {
		return Gap{}, false
	}
	g, ok := world.gap(ObservedScope(*e.AssetID))
	return g, ok && g.Confidence == ConfidenceStale
}

// imageName is the image an instance's line names, from the gap's scope.
func imageName(in Instance) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(in.ImageGap.Scope, "images:"), "@")
	return name
}

// comparable is inputs without the one an unresolved image left blank: that
// blank is a failed read, not a declaration, so it is never a difference.
func comparable(inputs map[string]any, in Instance) map[string]any {
	if in.ImageInput == "" || inputs == nil {
		return inputs
	}
	if _, ok := inputs[in.ImageInput]; !ok {
		return inputs
	}
	out := make(map[string]any, len(inputs))
	for k, v := range inputs {
		if k != in.ImageInput {
			out[k] = v
		}
	}
	return out
}
