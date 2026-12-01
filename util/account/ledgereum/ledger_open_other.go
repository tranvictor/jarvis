//go:build !darwin

package ledgereum

import kusb "github.com/karalabe/usb"

func openLedgerDevice(info kusb.DeviceInfo) (kusb.Device, error) {
	return info.Open()
}
