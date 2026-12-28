package workspace

import "golang.org/x/sys/windows"

// A Windows service in session 0 cannot open the owner's desktop browser.
func InteractiveHost() bool {
	user := windows.NewLazySystemDLL("user32.dll")
	desktop, _, _ := user.NewProc("OpenInputDesktop").Call(0, 0, 1)
	if desktop == 0 {
		return false
	}
	user.NewProc("CloseDesktop").Call(desktop)
	return true
}
