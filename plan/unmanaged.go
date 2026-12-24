package plan

// NamesNotChecked is the limit stated when the provider's guests could not be
// listed: a machine this plan creates was not checked against a guest of the
// same name that nothing accounts for.
const NamesNotChecked = "the provider's guests were not checked for one already carrying a name this plan would create"

// unmanagedNotes says when the guests were asked for and could not be read,
// and the plan creates something.
func unmanagedNotes(p *Plan, world Snapshot) {
	if world.Unmanaged != nil || world.UnmanagedError == "" {
		return
	}
	for _, e := range p.Entries {
		if e.Action == ActionCreate {
			p.Limits = append(p.Limits, NamesNotChecked+": "+world.UnmanagedError)
			return
		}
	}
}

// namesake is the ref of a guest nothing accounts for that carries the name
// these inputs would build a machine with, "" when there is none.
func namesake(inputs map[string]any, world Snapshot) string {
	name := BuiltNameInput(inputs)
	if name == "" {
		return ""
	}
	return world.Unmanaged[name]
}
