//go:build !windows

package source

// SignedInNow: asked of a Windows only.
func SignedInNow() (SignedIn, bool) { return SignedIn{}, false }
