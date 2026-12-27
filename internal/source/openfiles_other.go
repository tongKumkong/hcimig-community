//go:build !windows

package source

// OpenFilesNow: asked of a Windows only. Samba keeps this in a file of its own form.
func OpenFilesNow() (OpenFiles, bool) { return OpenFiles{}, false }
