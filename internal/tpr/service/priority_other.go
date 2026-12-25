//go:build !linux && !windows

package service

// RaisePriority does nothing here.
func RaisePriority() {}
