package service

import (
	"syscall"

	log "github.com/sirupsen/logrus"
)

const aboveNormalPriorityClass = 0x00008000

var setPriorityClass = kernel32.NewProc("SetPriorityClass")

// RaisePriority puts the running server ahead of other work when CPUs are busy. It
// never fails.
func RaisePriority() {
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return
	}
	if ok, _, errCall := setPriorityClass.Call(uintptr(self), aboveNormalPriorityClass); ok == 0 {
		log.Debugf("could not raise the server's priority: %v", errCall)
	}
}
