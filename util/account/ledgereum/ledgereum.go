package ledgereum

import (
	"fmt"
	"math/big"
	"sync"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	kusb "github.com/karalabe/usb"
	. "github.com/tranvictor/jarvis/common"
)

const (
	LEDGER_VENDOR_ID   uint16 = 0x2c97
	LEDGER_USAGE_ID    uint16 = 0xffa0
	LEDGER_ENDPOINT_ID int    = 0
)

var LEDGER_PRODUCT_IDS []uint16 = []uint16{
	// Device definitions taken from
	// https://github.com/LedgerHQ/ledger-live/blob/38012bc8899e0f07149ea9cfe7e64b2c146bc92b/libs/ledgerjs/packages/devices/src/index.ts

	// Original product IDs
	0x0000, /* Ledger Blue */
	0x0001, /* Ledger Nano S */
	0x0004, /* Ledger Nano X */
	0x0005, /* Ledger Nano S Plus */
	0x0006, /* Ledger Nano FTS */
	0x0007, /* Ledger Flex */
	0x0008, /* Ledger Nano Gen5 */

	// Model byte only (MM00). Ledger ids are MMII: the high byte is the model and the
	// low byte is the interface mask. The dashboard uses 0x5011 for a Nano S Plus.
	// With an app open, the same device reports 0x5000.
	0x1000, /* Ledger Nano S */
	0x4000, /* Ledger Nano X */
	0x5000, /* Ledger Nano S Plus */
	0x6000, /* Ledger Stax */
	0x7000, /* Ledger Flex */
	0x8000, /* Ledger Nano Gen5 */

	0x0015, /* HID + U2F + WebUSB Ledger Blue */
	0x1015, /* HID + U2F + WebUSB Ledger Nano S */
	0x4015, /* HID + U2F + WebUSB Ledger Nano X */
	0x5015, /* HID + U2F + WebUSB Ledger Nano S Plus */
	0x6015, /* HID + U2F + WebUSB Ledger Nano FTS */

	0x0011, /* HID + WebUSB Ledger Blue */
	0x1011, /* HID + WebUSB Ledger Nano S */
	0x4011, /* HID + WebUSB Ledger Nano X */
	0x5011, /* HID + WebUSB Ledger Nano S Plus */
	0x6011, /* HID + WebUSB Ledger Nano FTS */
}

type Ledgereum struct {
	driver         *ledgerDriver
	device         kusb.Device
	devmu          sync.Mutex
	deviceUnlocked bool
}

func NewLedgereum() (*Ledgereum, error) {
	return &Ledgereum{
		newLedgerDriver(),
		nil,
		sync.Mutex{},
		false,
	}, nil
}

func isLedger(info kusb.DeviceInfo) bool {
	if info.VendorID != LEDGER_VENDOR_ID {
		return false
	}
	if info.UsagePage != LEDGER_USAGE_ID && info.Interface != LEDGER_ENDPOINT_ID {
		return false
	}
	model := info.ProductID & 0xff00
	for _, id := range LEDGER_PRODUCT_IDS {
		if info.ProductID == id || model == id {
			return true
		}
	}
	return false
}

func (self *Ledgereum) Unlock() error {
	self.devmu.Lock()
	defer self.devmu.Unlock()
	// infos, err := kusb.Enumerate(LEDGER_VENDOR_ID, 0)
	infos, err := kusb.Enumerate(0, 0)
	if err != nil {
		return err
	}
	if len(infos) == 0 {
		return fmt.Errorf("Ledger device is not found")
	} else {
		for i, info := range infos {
			DebugPrintf("Device %d: Vendor ID: %d, %v\n", i, info.VendorID, info)
			if !isLedger(info) {
				continue
			}
			DebugPrintf("setting up device instance...")
			self.device, err = openLedgerDevice(info)
			DebugPrintf("done. Instance: %v, err: %v\n", self.device, err)
			if err != nil {
				return err
			}
			if err = self.driver.Open(self.device, ""); err != nil {
				return err
			}
			break
		}
	}

	if self.device == nil {
		return fmt.Errorf("Ledger device is not found")
	}

	self.deviceUnlocked = true
	return nil
}

func (self *Ledgereum) Derive(path accounts.DerivationPath) (common.Address, error) {
	return self.driver.Derive(path)
}

func (self *Ledgereum) Sign(
	path accounts.DerivationPath,
	tx *types.Transaction,
	chainID *big.Int,
) (common.Address, *types.Transaction, error) {
	return self.driver.SignTx(path, tx, chainID)
}
