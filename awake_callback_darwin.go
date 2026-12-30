//go:build darwin && cgo

package main

import "C"
import "sync"

var (
	wakeCallbackMu sync.RWMutex
	wakeCallback   func(string)
)

func setWakeCallback(fn func(string)) {
	wakeCallbackMu.Lock()
	wakeCallback = fn
	wakeCallbackMu.Unlock()
}

//export dshPowerEvent
func dshPowerEvent(kind C.int) {
	var reason string
	switch int(kind) {
	case 1:
		reason = "system-wake"
	case 2:
		reason = "ac-restored"
	default:
		return
	}
	wakeCallbackMu.RLock()
	fn := wakeCallback
	wakeCallbackMu.RUnlock()
	if fn != nil {
		go fn(reason)
	}
}
