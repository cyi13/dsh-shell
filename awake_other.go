//go:build !darwin || !cgo

package main

func setKeepAwake(bool)            {}
func setWakeMonitor(bool)          {}
func setWakeCallback(func(string)) {}
func awakeStatus() string          { return "" }
