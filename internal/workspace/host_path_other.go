//go:build !windows

package workspace

// readRegistryEnvironment has nothing to read outside Windows.
func readRegistryEnvironment() registryEnvironment { return registryEnvironment{} }
