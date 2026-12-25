package service

import (
	"io"
	"os"

	log "github.com/sirupsen/logrus"
)

// RaisePriority puts the running server ahead of other work when CPUs are busy. It
// does nothing unless the server runs as the installed service, and never fails.
func RaisePriority() {
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || !inOwnUnit(string(raw)) {
		return
	}
	go func() {
		raised, errRaise := NewManager(io.Discard).raiseWeight()
		if errRaise != nil {
			log.Debugf("could not set the service's CPU weight: %v", errRaise)
		} else if raised {
			log.Infof("set the service's CPU weight to %s, so requests stay fast while the machine is busy", cpuWeight)
		}
	}()
}
