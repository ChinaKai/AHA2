//go:build !windows

package workspace

import "os"

func localAgyHome() (string, error) { return os.UserHomeDir() }
