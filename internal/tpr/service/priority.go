package service

import (
	"path"
	"strings"
)

// cpuWeight is the server's share of a busy CPU next to the user's other services and
// sessions, which have 100 each. The server needs little CPU but every request waits
// for it, so on an overloaded machine it should go first. On an idle machine the
// weight changes nothing.
const cpuWeight = "1000"

// inOwnUnit reports whether /proc/self/cgroup places this process in the installed
// service, rather than in a terminal, a test or a container.
func inOwnUnit(cgroup string) bool {
	for _, line := range strings.Split(cgroup, "\n") {
		if group, ok := strings.CutPrefix(line, "0::"); ok {
			return path.Base(strings.TrimSpace(group)) == unitName
		}
	}
	return false
}

// raiseWeight gives a unit without a CPU weight of its own the server's weight until
// it stops. Units written by older versions have none, and an update does not rewrite
// them. A weight the user set is left alone.
func (m *Manager) raiseWeight() (bool, error) {
	stdout, _, err := m.systemctl("show", "--property=CPUWeight", "--value", unitName)
	if err != nil {
		return false, err
	}
	if value := strings.TrimSpace(stdout); value != "[not set]" && value != "" {
		return false, nil
	}
	_, _, err = m.systemctl("set-property", "--runtime", unitName, "CPUWeight="+cpuWeight)
	return err == nil, err
}
