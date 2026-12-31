//go:build !linux && !windows

package studio

// Same-directory links publish a completed archive without replacing an
// existing name. close removes only the temporary link we created.
func (o *backupOutput) publishExclusive() error {
	return o.root.Link(o.part, o.name)
}
