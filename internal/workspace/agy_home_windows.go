package workspace

import "golang.org/x/sys/windows"

// Same known folder as Environment.GetFolderPath("UserProfile"), without
// launching PowerShell solely to discover the native user's home.
func localAgyHome() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_Profile, 0)
}
