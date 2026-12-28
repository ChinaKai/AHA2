package workspace

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type windowsSelection struct {
	key     registry.Key
	name    string
	lock    windows.Handle
	changed bool
}

// A service, an inherited shell override or an administrator-provided
// selector cannot safely be treated as the interactive user's default.
func OpenProfileSelection(provider string) (ProfileSelection, error) {
	if !InteractiveHost() {
		return nil, ErrProfileUnsupported
	}
	name := "CODEX_HOME"
	overrides := []string{"CODEX_API_KEY", "OPENAI_API_KEY", "CODEX_ACCESS_TOKEN"}
	if provider == "claude" {
		name = "CLAUDE_CONFIG_DIR"
		env := map[string]string{}
		ManagedClaudeEnvironment(env)
		overrides = []string{"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR", "CLAUDE_CODE_USE_GATEWAY"}
		for key := range env {
			overrides = append(overrides, key)
		}
	}
	machine, err := registry.OpenKey(registry.LOCAL_MACHINE, machineEnvironmentKey, registry.QUERY_VALUE)
	if err != nil {
		return nil, ErrProfileUnsupported
	}
	defer machine.Close()
	user, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return nil, ErrProfileUnsupported
	}
	absent := func(k registry.Key, n string) bool {
		_, _, err := k.GetValue(n, nil)
		return err == registry.ErrNotExist
	}
	for _, key := range overrides {
		if os.Getenv(key) != "" || !absent(machine, key) || !absent(user, key) {
			user.Close()
			return nil, ErrProfileUnsupported
		}
	}
	if !absent(machine, name) {
		user.Close()
		return nil, ErrProfileUnsupported
	}
	identity, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		user.Close()
		return nil, ErrProfileUnsupported
	}
	mutex, _ := windows.UTF16PtrFromString("Global\\AHA2.Profile." + identity.User.Sid.String() + "." + name)
	handle, err := windows.CreateMutex(nil, false, mutex)
	if err != nil {
		if handle != 0 {
			windows.CloseHandle(handle)
		}
		user.Close()
		return nil, ErrHostLoginBusy
	}
	return &windowsSelection{key: user, name: name, lock: handle}, nil
}

func (s *windowsSelection) Read() (string, error) {
	value, kind, err := s.key.GetStringValue(s.name)
	if err == registry.ErrNotExist {
		value = ""
	} else if err != nil || kind != registry.SZ || value == "" {
		return "", ErrProfileUnsupported
	}
	if os.Getenv(s.name) != value {
		return "", ErrHostLoginTarget
	}
	return value, nil
}

func (s *windowsSelection) Change(from, to string) error {
	if value, err := s.Read(); err != nil || value != from {
		return ErrHostLoginTarget
	}
	set := func(value string) error {
		if value == "" {
			return os.Unsetenv(s.name)
		}
		return os.Setenv(s.name, value)
	}
	if err := set(to); err != nil {
		return err
	}
	var err error
	if to == "" {
		err = s.key.DeleteValue(s.name)
	} else {
		err = s.key.SetStringValue(s.name, to)
	}
	if err != nil {
		_ = set(from)
		return err
	}
	s.changed = true
	return nil
}

func (s *windowsSelection) Close() {
	defer windows.CloseHandle(s.lock)
	defer s.key.Close()
	if s.changed {
		// Ask Explorer to refresh its environment for newly launched terminals.
		label, _ := windows.UTF16PtrFromString("Environment")
		windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW").Call(0xffff, 0x1a, 0, uintptr(unsafe.Pointer(label)), 2, 1000, 0)
	}
}
