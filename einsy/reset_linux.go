package einsy

import (
	"context"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The Einsy's RPi header resets the printer through BCM pin 22, PrusaLink's
// RESET_PIN. The pin drives a transistor, so high holds the reset and low
// lets go.
const (
	resetPin  = 22
	resetHold = 100 * time.Millisecond
)

// The GPIO character device's v2 interface, from linux/gpio.h. x/sys has no
// types for it.
const (
	gpioV2LineFlagOutput = 1 << 3
	gpioV2GetLineIoctl   = 0xC250B407 // _IOWR(0xB4, 0x07, struct gpio_v2_line_request)
	gpioV2SetValuesIoctl = 0xC010B40F // _IOWR(0xB4, 0x0F, struct gpio_v2_line_values)
)

type gpioV2LineConfigAttribute struct {
	id      uint32
	padding uint32
	value   uint64
	mask    uint64
}

type gpioV2LineConfig struct {
	flags    uint64
	numAttrs uint32
	padding  [5]uint32
	attrs    [10]gpioV2LineConfigAttribute
}

type gpioV2LineRequest struct {
	offsets         [64]uint32
	consumer        [32]byte
	config          gpioV2LineConfig
	numLines        uint32
	eventBufferSize uint32
	padding         [5]uint32
	fd              int32
}

type gpioV2LineValues struct {
	bits uint64
	mask uint64
}

// resetPi resets a printer on the RPi header, PrusaLink's _reset_pi: the pin
// goes high and low again at once, and stays low. chip is the GPIO character
// device of the header, /dev/gpiochip0 on every Pi before the Pi 5.
//
// ponytail: not yet run against a printer; PrusaLink's wiringpi sequence is
// copied as it is.
func resetPi(ctx context.Context, chip string) error {
	fd, err := unix.Open(chip, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("einsy: reset pin: %w", err)
	}
	defer func() { _ = unix.Close(fd) }() // only the line request matters

	req := gpioV2LineRequest{numLines: 1}
	req.offsets[0] = resetPin
	copy(req.consumer[:], "prusa-connect")
	req.config.flags = gpioV2LineFlagOutput

	if err = ioctl(fd, gpioV2GetLineIoctl, unsafe.Pointer(&req)); err != nil {
		return fmt.Errorf("einsy: reset pin %d on %s: %w", resetPin, chip, err)
	}
	defer func() { _ = unix.Close(int(req.fd)) }() // closing releases the line either way

	for _, high := range []bool{true, false} {
		if err = setLine(int(req.fd), high); err != nil {
			return err
		}
	}

	if err = sleep(ctx, resetHold); err != nil {
		return err
	}

	return setLine(int(req.fd), false)
}

func setLine(fd int, high bool) error {
	v := gpioV2LineValues{mask: 1}
	if high {
		v.bits = 1
	}

	if err := ioctl(fd, gpioV2SetValuesIoctl, unsafe.Pointer(&v)); err != nil {
		return fmt.Errorf("einsy: reset pin: %w", err)
	}

	return nil
}

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, uintptr(arg)); errno != 0 {
		return errno
	}

	return nil
}

// The kernel reads these structs at fixed sizes; a layout that drifts on a
// 32-bit board fails the build here instead of the ioctl on the printer.
var (
	_ [592]byte = [unsafe.Sizeof(gpioV2LineRequest{})]byte{}
	_ [16]byte  = [unsafe.Sizeof(gpioV2LineValues{})]byte{}
)
