//go:build !darwin

package claudeaccount

func newDefaultLocalStore(home func() (string, error)) localCredentialStore {
	return newFileLocalStore(home)
}
