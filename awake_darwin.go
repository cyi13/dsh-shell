//go:build darwin && cgo

package main

/*
#cgo CFLAGS: -fblocks
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include <IOKit/IOMessage.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <IOKit/ps/IOPowerSources.h>
#include <IOKit/ps/IOPSKeys.h>
#include <dispatch/dispatch.h>
#include <notify.h>

extern void dshPowerEvent(int kind);

// 用同一串行队列处理供电变化、系统唤醒和服务退出，不依赖 WebView 的生命周期。
static dispatch_queue_t powerQueue(void) {
    static dispatch_queue_t queue;
    static dispatch_once_t once;
    dispatch_once(&once, ^{ queue = dispatch_queue_create("com.dsh.desktop.power", DISPATCH_QUEUE_SERIAL); });
    return queue;
}
static int powerListener = -1;
static bool keepAwakeEnabled = false;
static bool wakeMonitorEnabled = false;
static int lastAC = -1;
static IOPMAssertionID assertion = kIOPMNullAssertionID;
static io_connect_t rootPort = 0;
static IONotificationPortRef notifyPort = NULL;
static io_object_t notifierObject = 0;
enum { Off, Battery, Active, Failed };
static int state = Off;

static void updatePower(void) {
    bool needSnapshot = keepAwakeEnabled || wakeMonitorEnabled;
    CFTypeRef snapshot = needSnapshot ? IOPSCopyPowerSourcesInfo() : NULL;
    CFStringRef source = snapshot ? IOPSGetProvidingPowerSourceType(snapshot) : NULL;
    bool ac = source && CFEqual(source, CFSTR(kIOPSACPowerValue));

    if (source) {
        if (wakeMonitorEnabled && lastAC == 0 && ac) {
            dshPowerEvent(2);
        }
        lastAC = ac ? 1 : 0;
    }

    if (!keepAwakeEnabled) {
        state = Off;
        if (assertion != kIOPMNullAssertionID) {
            if (IOPMAssertionRelease(assertion) == kIOReturnSuccess) assertion = kIOPMNullAssertionID;
            else state = Failed;
        }
    } else {
        state = !source ? Failed : ac ? Active : Battery;
        if (ac && assertion == kIOPMNullAssertionID) {
            IOPMAssertionID id;
            if (IOPMAssertionCreateWithName(kIOPMAssertionTypePreventUserIdleSystemSleep,
                kIOPMAssertionLevelOn, CFSTR("DshShell remote access"), &id) == kIOReturnSuccess) {
                assertion = id;
            } else state = Failed;
        } else if (!ac && assertion != kIOPMNullAssertionID) {
            if (IOPMAssertionRelease(assertion) == kIOReturnSuccess) assertion = kIOPMNullAssertionID;
            else state = Failed;
        }
    }
    if (snapshot) CFRelease(snapshot);
}

static void syncPowerListener(void) {
    bool needPower = keepAwakeEnabled || wakeMonitorEnabled;
    if (needPower && powerListener < 0) {
        int token;
        if (notify_register_dispatch(kIOPSNotifyPowerSource, &token, powerQueue(), ^(int t) {
            if (t == powerListener) updatePower();
        }) != NOTIFY_STATUS_OK) {
            if (keepAwakeEnabled) state = Failed;
            return;
        }
        powerListener = token;
    } else if (!needPower && powerListener >= 0) {
        notify_cancel(powerListener);
        powerListener = -1;
        lastAC = -1;
    }
}

static void sleepCallback(void *refcon, io_service_t service, natural_t messageType, void *messageArgument) {
    (void)refcon;
    (void)service;
    switch (messageType) {
    case kIOMessageCanSystemSleep:
    case kIOMessageSystemWillSleep:
        if (rootPort != 0) {
            IOAllowPowerChange(rootPort, (long)messageArgument);
        }
        break;
    case kIOMessageSystemHasPoweredOn:
        if (wakeMonitorEnabled) {
            dshPowerEvent(1);
        }
        break;
    default:
        break;
    }
}

static void setPower(bool enabled) {
    dispatch_sync(powerQueue(), ^{
        keepAwakeEnabled = enabled;
        syncPowerListener();
        updatePower();
    });
}

static void setWake(bool enabled) {
    dispatch_sync(powerQueue(), ^{
        wakeMonitorEnabled = enabled;
        if (enabled && rootPort == 0) {
            rootPort = IORegisterForSystemPower(NULL, &notifyPort, sleepCallback, &notifierObject);
            if (rootPort != 0 && notifyPort != NULL) {
                IONotificationPortSetDispatchQueue(notifyPort, powerQueue());
            }
        } else if (!enabled && rootPort != 0) {
            IODeregisterForSystemPower(&notifierObject);
            IOServiceClose(rootPort);
            rootPort = 0;
            notifierObject = 0;
            if (notifyPort != NULL) {
                IONotificationPortDestroy(notifyPort);
                notifyPort = NULL;
            }
        }
        syncPowerListener();
        updatePower();
    });
}

static int powerState(void) {
    __block int result;
    dispatch_sync(powerQueue(), ^{ result = state; });
    return result;
}
*/
import "C"

func setKeepAwake(enabled bool)   { C.setPower(C.bool(enabled)) }
func setWakeMonitor(enabled bool) { C.setWake(C.bool(enabled)) }

func awakeStatus() string {
	switch C.powerState() {
	case C.Active:
		return "已接通电源，正在阻止系统空闲睡眠"
	case C.Battery:
		return "未接通交流电源，跟随系统睡眠设置"
	case C.Failed:
		return "电源管理操作失败，请检查系统电源状态"
	}
	return "跟随系统睡眠设置"
}
