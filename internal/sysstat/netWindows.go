//go:build windows

// Package sysstat reads computer-wide numbers (internet use from all apps) for the window's graphs.
package sysstat

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// hardwareInterface is bit 0 of MIB_IF_ROW2.InterfaceAndOperStatusFlags ("HardwareInterface").
const hardwareInterface = 0x01

// NetBytes returns the total bytes received and sent by this PC since its network adapters
// started, over every adapter that is up (Wi-Fi, Ethernet, ...). The window turns two
// readings into download/upload speeds. The loopback adapter (this PC talking to itself)
// is left out.
// Only hardware adapters count: a VPN or virtual switch carries the same traffic again on
// top of the real network card, so counting it too would show double.
func NetBytes() (rx, tx uint64, err error) {
	size := uint32(16 << 10)
	var buf []uint64 // uint64 keeps the struct memory 8-byte aligned
	for {
		buf = make([]uint64, size/8+1)
		err = windows.GetAdaptersAddresses(windows.AF_UNSPEC,
			windows.GAA_FLAG_SKIP_UNICAST|windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER,
			0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err != windows.ERROR_BUFFER_OVERFLOW {
			break
		}
	}
	if err != nil {
		return 0, 0, err
	}
	for a := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); a != nil; a = a.Next {
		if a.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK || a.OperStatus != windows.IfOperStatusUp {
			continue
		}
		row := windows.MibIfRow2{InterfaceIndex: a.IfIndex}
		if row.InterfaceIndex == 0 {
			row.InterfaceIndex = a.Ipv6IfIndex
		}
		if windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &row) != nil {
			continue
		}
		if row.InterfaceAndOperStatusFlags&hardwareInterface == 0 {
			continue
		}
		rx += row.InOctets
		tx += row.OutOctets
	}
	return rx, tx, nil
}
