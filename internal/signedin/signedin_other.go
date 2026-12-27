//go:build !windows

package signedin

// Now: asked of a Windows only.
func Now() (State, bool) { return State{}, false }
