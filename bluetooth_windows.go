package main

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func startBluetooth(b *bench, port string) error {
	port = strings.ToUpper(strings.TrimSpace(port))
	number, err := strconv.Atoi(strings.TrimPrefix(port, "COM"))
	if err != nil || number < 1 || number > 65535 || port != "COM"+strconv.Itoa(number) {
		return fmt.Errorf("invalid Bluetooth port %q, expected COM followed by its number", port)
	}
	log.Printf("Bluetooth: waiting for PhonePilot-MotorDebug on outgoing %s", port)
	go func() {
		for {
			if err := bluetoothSession(b, port); err != nil {
				log.Printf("Bluetooth %s: %v", port, err)
			}
			time.Sleep(2 * time.Second)
		}
	}()
	return nil
}

func bluetoothSession(b *bench, port string) error {
	path, err := syscall.UTF16PtrFromString("\\\\.\\" + port)
	if err != nil {
		return err
	}
	handle, err := syscall.CreateFile(path, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(handle)

	// COMMTIMEOUTS: return bytes as they arrive, or after at most 200 ms.
	timeouts := [5]uint32{^uint32(0), ^uint32(0), 200, 0, 300}
	setTimeouts := syscall.NewLazyDLL("kernel32.dll").NewProc("SetCommTimeouts")
	if result, _, err := setTimeouts.Call(uintptr(handle), uintptr(unsafe.Pointer(&timeouts))); result == 0 {
		return fmt.Errorf("SetCommTimeouts: %w", err)
	}
	log.Printf("Bluetooth %s opened", port)
	lastState := time.Now()
	first := true
	var batch strings.Builder
	var pending []byte
	overflow := false
	buffer := make([]byte, 2048)
	for time.Since(lastState) < 5*time.Second {
		var received uint32
		if err := syscall.ReadFile(handle, buffer, &received, nil); err != nil {
			return err
		}
		for _, c := range buffer[:received] {
			if c != '\n' {
				if len(pending) >= 512 {
					overflow = true
				} else if !overflow {
					pending = append(pending, c)
				}
				continue
			}
			line := strings.TrimRight(string(pending), "\r")
			pending = pending[:0]
			if overflow {
				overflow = false
				continue
			}
			if payload, ok := strings.CutPrefix(line, "LOG "); ok {
				if batch.Len()+len(payload)+1 <= bluetoothBatchLimit {
					batch.WriteString(payload + "\n")
				}
				continue
			}
			reply, err := b.bluetoothReply("Bluetooth:"+port, "Bluetooth "+port, line, batch.String(), first)
			if errors.Is(err, errInvalidBluetoothFrame) {
				continue
			}
			if err != nil {
				return err
			}
			batch.Reset()
			first = false
			lastState = time.Now()
			var written uint32
			if err := syscall.WriteFile(handle, []byte(reply), &written, nil); err != nil {
				return err
			}
			if int(written) != len(reply) {
				return fmt.Errorf("incomplete Bluetooth write")
			}
		}
	}
	return fmt.Errorf("no authenticated status from ESP32")
}
