// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

// Bits of the modified attributes of an object, as in common.h of Nagios. Clients read them, and
// retained_*_attribute_mask uses them to tell what is not kept across restarts.
const (
	ModNotifications       uint64 = 1 << 0
	ModActiveChecks        uint64 = 1 << 1
	ModPassiveChecks       uint64 = 1 << 2
	ModEventHandlerEnabled uint64 = 1 << 3
	ModFlapDetection       uint64 = 1 << 4
	ModPerformanceData     uint64 = 1 << 6
	ModObsess              uint64 = 1 << 7
	ModEventHandlerCommand uint64 = 1 << 8
	ModCheckCommand        uint64 = 1 << 9
	ModCheckInterval       uint64 = 1 << 10
	ModRetryInterval       uint64 = 1 << 11
	ModMaxCheckAttempts    uint64 = 1 << 12
	ModFreshnessChecks     uint64 = 1 << 13
	ModCheckTimeperiod     uint64 = 1 << 14
	ModCustomVariable      uint64 = 1 << 15
	ModNotifTimeperiod     uint64 = 1 << 16
	ModHandlerTimeperiod   uint64 = 1 << 17
)

// ModifiedBit returns the bit of an attribute, 0 when Nagios has none for it.
func (a Attribute) ModifiedBit() uint64 {
	switch a {
	case AttrNotifications, AttrHostNotifications, AttrServiceNotifications:
		return ModNotifications
	case AttrExecuteHostChecks, AttrExecuteServiceChecks:
		return ModActiveChecks
	case AttrAcceptPassiveHost, AttrAcceptPassiveService:
		return ModPassiveChecks
	case AttrEventHandlers:
		return ModEventHandlerEnabled
	case AttrFlapDetection:
		return ModFlapDetection
	case AttrPerformanceData:
		return ModPerformanceData
	case AttrObsess, AttrObsessOverHosts, AttrObsessOverServices:
		return ModObsess
	case AttrEventHandler, AttrGlobalHostEventHandler, AttrGlobalServiceEventHandler:
		return ModEventHandlerCommand
	case AttrCheckCommand:
		return ModCheckCommand
	case AttrCheckInterval:
		return ModCheckInterval
	case AttrRetryInterval:
		return ModRetryInterval
	case AttrMaxCheckAttempts:
		return ModMaxCheckAttempts
	case AttrCheckHostFreshness, AttrCheckServiceFreshness:
		return ModFreshnessChecks
	case AttrCheckPeriod:
		return ModCheckTimeperiod
	case AttrEventHandlerPeriod:
		return ModHandlerTimeperiod
	case AttrNotificationPeriod, AttrHostNotificationPeriod, AttrServiceNotificationPeriod:
		return ModNotifTimeperiod
	default:
	}
	if _, ok := a.CustomVar(); ok {
		return ModCustomVariable
	}
	return 0
}

// ConcernsObject reports whether a program or contact attribute is about hosts, or about
// services. Those that make no difference concern both.
func (a Attribute) ConcernsObject(objType ObjectType) bool {
	switch a {
	case AttrExecuteHostChecks, AttrAcceptPassiveHost, AttrCheckHostFreshness, AttrObsessOverHosts,
		AttrGlobalHostEventHandler, AttrHostNotifications, AttrHostNotificationPeriod:
		return objType == ObjectHost
	case AttrExecuteServiceChecks, AttrAcceptPassiveService, AttrCheckServiceFreshness, AttrObsessOverServices,
		AttrGlobalServiceEventHandler, AttrServiceNotifications, AttrServiceNotificationPeriod:
		return objType == ObjectService
	default:
		return true
	}
}
