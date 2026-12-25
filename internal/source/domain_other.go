//go:build !windows

package source

// localDomain: only a Windows says whether it is a member of a domain.
func localDomain() string { return "" }
