//go:build darwin && cgo

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestKeepAwakeOnAC(t *testing.T) {
	power, err := exec.Command("/usr/bin/pmset", "-g", "batt").Output()
	if err != nil {
		t.Fatal(err)
	}
	ac := strings.Contains(string(power), "'AC Power'")
	check := func(want int) {
		t.Helper()
		out, err := exec.Command("/usr/bin/pmset", "-g", "assertions").Output()
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, fmt.Sprintf("pid %d(", os.Getpid())) && strings.Contains(line, "DshShell remote access") {
				if !strings.Contains(line, "PreventUserIdleSystemSleep") {
					t.Fatal("电源断言类型错误")
				}
				count++
			}
		}
		if count != want {
			t.Fatalf("当前断言数 %d，期望 %d，状态：%s", count, want, awakeStatus())
		}
	}
	defer setKeepAwake(false)
	setKeepAwake(true)
	setKeepAwake(true)
	if ac {
		check(1)
	} else {
		check(0)
	}
	setKeepAwake(false)
	check(0)
}

func TestWakeMonitorLifecycle(t *testing.T) {
	defer func() {
		setWakeCallback(nil)
		setWakeMonitor(false)
		setKeepAwake(false)
	}()
	setKeepAwake(false)
	setWakeMonitor(true)
	setWakeMonitor(true)
	if got := awakeStatus(); got != "跟随系统睡眠设置" {
		t.Fatalf("仅开启唤醒监听不应改变防休眠状态，got=%q", got)
	}
	setWakeMonitor(false)
	setWakeMonitor(false)
}
