package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const bluetoothBatchLimit = 8192

var errInvalidBluetoothFrame = errors.New("invalid Bluetooth status frame")

func bluetoothMAC(key, payload string) []byte {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(payload))
	return mac.Sum(nil)
}

func (b *bench) bluetoothReply(id, link, line, logs string, first bool) (string, error) {
	fields := strings.Fields(line)
	// Keep the STATE3 prefix so existing Android bridges forward calibrated frames.
	frontPercent := len(fields) == 11 && fields[0] == "STATE3" && fields[9] == "FRONT_PCT"
	withServos := frontPercent || (len(fields) == 10 && (fields[0] == "STATE2" || fields[0] == "STATE3" || fields[0] == "STATE4"))
	if (!withServos && (len(fields) != 6 || fields[0] != "STATE")) || len(fields[1]) != 16 ||
		(fields[3] != "0" && fields[3] != "1") || (fields[4] != "0" && fields[4] != "1") {
		return "", errInvalidBluetoothFrame
	}
	pulse, err := strconv.Atoi(fields[2])
	last := len(fields) - 1
	signature, sigErr := hex.DecodeString(fields[last])
	if err != nil || !withinRange(pulse) || sigErr != nil ||
		!hmac.Equal(signature, bluetoothMAC(b.key, strings.Join(fields[:last], " "))) {
		return "", errors.New("invalid board status or DEBUG_BOARD_KEY mismatch")
	}
	var servos *servoState
	kind := "PULSE"
	if withServos {
		continuous := fields[0] == "STATE4"
		servos = parseServoState(fields[5:9], fields[0] != "STATE2", continuous, frontPercent)
		if servos == nil {
			return "", errors.New("invalid servo status")
		}
		kind = "PULSE2"
		if continuous {
			kind = "PULSE3"
		} else if frontPercent {
			kind = "PULSE4"
		}
	}
	requested, targets, accepted := b.updateBoard(id, link, pulse, fields[3] == "1", first || fields[4] == "1", logs, servos)
	if !accepted {
		return "", errors.New("another board is active")
	}
	payload := fmt.Sprintf("%s %s %s", kind, fields[1], commandPayload(requested, targets, withServos))
	return payload + " " + hex.EncodeToString(bluetoothMAC(b.key, payload)) + "\n", nil
}
