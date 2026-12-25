//go:build windows && desktop_precompiled

package desktop

import _ "embed"

// Generated from the five embedded sources in the disposable package tree.
// No runtime path lookup or writable assembly cache.
//
//go:embed native_readonly.dll
var nativeReadOnlyDLL []byte

func init() {
	nativeReadOnlyImage = nativeReadOnlyDLL
}
