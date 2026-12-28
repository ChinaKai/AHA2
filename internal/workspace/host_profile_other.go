//go:build !windows

package workspace

func OpenProfileSelection(provider string) (ProfileSelection, error) {
	return nil, ErrProfileUnsupported
}
