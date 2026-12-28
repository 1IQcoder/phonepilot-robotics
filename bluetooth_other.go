//go:build !windows

package main

import "errors"

func startBluetooth(_ *bench, _ string) error {
	return errors.New("Bluetooth COM mode is available on Windows")
}
