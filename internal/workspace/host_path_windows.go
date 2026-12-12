//go:build windows

package workspace

import "golang.org/x/sys/windows/registry"

const machineEnvironmentKey = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`

// readRegistryEnvironment reads the persisted machine and user environment
// directly from the registry, so variables an installer wrote after AHA
// started are visible without spawning a shell. A key that is missing or not
// readable contributes nothing.
func readRegistryEnvironment() registryEnvironment {
	return registryEnvironment{
		Machine: readRegistryStrings(registry.LOCAL_MACHINE, machineEnvironmentKey),
		User:    readRegistryStrings(registry.CURRENT_USER, "Environment"),
	}
}

func readRegistryStrings(root registry.Key, path string) map[string]string {
	values := map[string]string{}
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE|registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return values
	}
	defer key.Close()
	names, err := key.ReadValueNames(0)
	if err != nil {
		return values
	}
	for _, name := range names {
		// GetStringValue accepts REG_SZ and REG_EXPAND_SZ and returns the raw,
		// unexpanded text; expansion happens in expandWindowsEnvironment.
		if value, _, err := key.GetStringValue(name); err == nil {
			values[name] = value
		}
	}
	return values
}
