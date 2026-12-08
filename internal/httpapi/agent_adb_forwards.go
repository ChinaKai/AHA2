package httpapi

import (
	"strconv"
	"strings"

	"github.com/ChinaKai/AHA2/internal/hardware"
)

// adbForwardScope names one Task hardware binding for the forward registry.
// The configured target is part of the key: if the owner re-points the same
// group at another device, forwards created against the old target must not
// become removable through the new binding.
func adbForwardScope(taskID, groupID, target string) string {
	return taskID + "\x00" + groupID + "\x00" + target
}

// registeredADBForwardLocal is the local name recorded after a successful
// add. adb prints the port it picked for "tcp:0" instead of storing tcp:0 as
// the listener name, so that port is what a later --remove must name. Any
// unexpected output leaves the forward unrecorded, which only makes the later
// remove stricter.
func registeredADBForwardLocal(local string, result hardware.ADBExecResult) string {
	if local != "tcp:0" {
		return local
	}
	value := strings.TrimSpace(string(result.Stdout))
	if value == "" {
		return ""
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return ""
		}
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return ""
	}
	return "tcp:" + strconv.Itoa(port)
}

// adbForwardRegistry records the forward local names this AHA process created
// through the Agent ADB executor, and which Task hardware binding currently
// owns each name. adb keeps one host-wide listener table keyed by local name.
// The server holds adbForwardMu across the registry check, adb call and
// registry update, so a competing request sees the result of the first call.
//
// The registry is deliberately in-process. After a restart previously created
// forwards are no longer removable through the Agent API until they are
// created again; that is stricter, not permissive. A forward added or removed
// outside this path (owner on the host, adb server restart) can leave a stale
// entry for a reused port; see the review packet for that residual risk.
type adbForwardRegistry struct {
	ownerByLocal map[string]string
}

func newADBForwardRegistry() *adbForwardRegistry {
	return &adbForwardRegistry{ownerByLocal: make(map[string]string)}
}

func (registry *adbForwardRegistry) add(scope, local string) {
	if registry == nil || scope == "" || local == "" {
		return
	}
	// A dynamic allocation can reuse a port whose previous listener was
	// removed outside this process. The successful add owns that port now.
	registry.ownerByLocal[local] = scope
}

func (registry *adbForwardRegistry) remove(scope, local string) {
	if registry.allows(scope, local) {
		delete(registry.ownerByLocal, local)
	}
}

func (registry *adbForwardRegistry) allows(scope, local string) bool {
	return registry != nil && scope != "" && registry.ownerByLocal[local] == scope
}

func (registry *adbForwardRegistry) ownedByAnother(scope, local string) bool {
	if registry == nil || local == "tcp:0" {
		return false
	}
	owner, exists := registry.ownerByLocal[local]
	return exists && owner != scope
}
