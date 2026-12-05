//go:build !windows

package workspace

// os.MkdirTemp already restricts this directory to the current user.
func protectAgyBootstrapDir(string) error { return nil }
