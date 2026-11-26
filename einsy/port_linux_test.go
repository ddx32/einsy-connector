package einsy

import "testing"

func TestThePiHeaderUARTIsRecognised(t *testing.T) {
	for dev, want := range map[string]bool{
		"/sys/devices/platform/soc/20201000.serial/tty/ttyAMA0":                                       true,
		"/sys/devices/platform/soc/3f201000.serial/3f201000.serial:0/3f201000.serial:0.0/tty/ttyAMA0": true,
		"/sys/devices/platform/soc/3f980000.usb/usb1/1-1/1-1:1.0/tty/ttyACM0":                         false,
	} {
		if got := rpiUART.MatchString(dev); got != want {
			t.Errorf("%s: %v, want %v", dev, got, want)
		}
	}
}
