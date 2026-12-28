package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

const (
	servoCenter     = 90
	frontChannel    = 0
	maxFrontPercent = 100
	cameraChannel   = 2
	maxCameraSpeed  = 100
)

type servoState struct {
	angles           [3]int
	mask             int
	min              int
	max              int
	continuousCamera bool
	frontPercent     bool
}

// Wire order: front steering, second steering output, camera, ready bitmask.
func parseServoState(fields []string, fullRange, continuousCamera, frontPercent bool) *servoState {
	if len(fields) != 4 {
		return nil
	}
	mask, err := strconv.Atoi(fields[3])
	if err != nil || mask < 0 || mask > 7 {
		return nil
	}
	state := &servoState{mask: mask, min: 80, max: 100, continuousCamera: continuousCamera, frontPercent: frontPercent}
	if fullRange {
		state.min, state.max = 0, 180
	}
	for i := range state.angles {
		angle, err := strconv.Atoi(fields[i])
		low, high := state.min, state.max
		if i == cameraChannel && continuousCamera {
			low, high = -maxCameraSpeed, maxCameraSpeed
		} else if i == frontChannel && frontPercent {
			low, high = 0, maxFrontPercent
		}
		if err != nil || angle < low || angle > high {
			return nil
		}
		state.angles[i] = angle
	}
	return state
}

func commandPayload(pulse int, targets [3]int, withServos bool) string {
	if !withServos {
		return strconv.Itoa(pulse)
	}
	return fmt.Sprintf("%d %d %d %d", pulse, targets[0], targets[1], targets[2])
}

// Called with bench.mu held.
func (b *bench) panelServos(now time.Time) any {
	if !b.online(now) || b.servos == nil {
		return nil
	}
	result := map[string]any{
		"angles": b.servos.angles,
		"mask":   b.servos.mask,
		"min":    b.servos.min,
		"max":    b.servos.max,
	}
	if b.servos.continuousCamera {
		result["cameraSpeed"] = b.servos.angles[cameraChannel]
	}
	if b.servos.frontPercent {
		result["frontPercent"] = b.servos.angles[frontChannel]
	}
	return result
}

func (b *bench) servoCommand(w http.ResponseWriter, r *http.Request) {
	var cmd struct {
		Channel *int `json:"channel"`
		Angle   *int `json:"angle"`
		Delta   *int `json:"delta"`
		Percent *int `json:"percent"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128))
	if err := decoder.Decode(&cmd); err != nil || decoder.Decode(new(any)) != io.EOF ||
		cmd.Channel == nil || *cmd.Channel < 0 || *cmd.Channel >= 3 ||
		(cmd.Percent != nil && (cmd.Angle != nil || cmd.Delta != nil)) ||
		(cmd.Percent == nil && (cmd.Angle == nil) == (cmd.Delta == nil)) {
		http.Error(w, "Неверная команда сервопривода", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.online(time.Now()) || !b.boardReady || b.servos == nil || b.servos.mask&(1<<*cmd.Channel) == 0 {
		http.Error(w, "Этот серво-выход ESP32 пока недоступен", http.StatusConflict)
		return
	}
	channel := *cmd.Channel
	if cmd.Percent != nil {
		if channel != frontChannel || !b.servos.frontPercent || *cmd.Percent < 0 || *cmd.Percent > maxFrontPercent {
			http.Error(w, "Для управления GPIO23 в процентах нужна обновлённая прошивка и значение от 0 до 100", http.StatusBadRequest)
			return
		}
		b.servoTargets[channel] = *cmd.Percent
		b.addLog(fmt.Sprintf("Переднее рулевое GPIO23: задано %d%%", *cmd.Percent))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if channel == frontChannel && b.servos.frontPercent {
		http.Error(w, "Переднее рулевое GPIO23 управляется в процентах", http.StatusBadRequest)
		return
	}
	if channel == cameraChannel && b.servos.continuousCamera {
		http.Error(w, "Камера управляется скоростью вращения", http.StatusBadRequest)
		return
	}
	low, high := b.servos.min, b.servos.max
	if cmd.Delta != nil {
		step := *cmd.Delta
		if step == 0 || step < -180 || step > 180 {
			http.Error(w, "Шаг должен быть от 1 до 180°", http.StatusBadRequest)
			return
		}
		// Use the latest target so every click counts while the board catches up.
		b.servoTargets[channel] = max(low, min(high, b.servoTargets[channel]+step))
	} else {
		if *cmd.Angle < low || *cmd.Angle > high {
			http.Error(w, fmt.Sprintf("Допустимый угол от %d до %d°", low, high), http.StatusBadRequest)
			return
		}
		b.servoTargets[channel] = *cmd.Angle
	}
	if channel == cameraChannel {
		b.addLog(fmt.Sprintf("Камера GPIO18: задан угол %d°", b.servoTargets[channel]))
	}
	w.WriteHeader(http.StatusNoContent)
}

func (b *bench) cameraCommand(w http.ResponseWriter, r *http.Request) {
	var cmd struct {
		Speed *int   `json:"speed"`
		Lease uint64 `json:"lease"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128))
	if err := decoder.Decode(&cmd); err != nil || decoder.Decode(new(any)) != io.EOF ||
		(cmd.Speed == nil) == (cmd.Lease == 0) ||
		(cmd.Speed != nil && (*cmd.Speed < -maxCameraSpeed || *cmd.Speed > maxCameraSpeed)) {
		http.Error(w, "Скорость должна быть от −100 до 100%", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.expire(now)
	var lease uint64
	switch {
	case cmd.Speed != nil && *cmd.Speed == 0:
		b.stopCamera("команда остановки от панели")
	case !b.cameraReady(now):
		http.Error(w, "Серво непрерывного вращения пока недоступно", http.StatusConflict)
		return
	case cmd.Speed != nil:
		b.cameraLease++
		b.servoTargets[cameraChannel] = *cmd.Speed
		b.addLog(fmt.Sprintf("Камера GPIO18: получена команда %+d%%", *cmd.Speed))
		b.lastCameraPanel = now
		lease = b.cameraLease
	case cmd.Lease == b.cameraLease && !b.lastCameraPanel.IsZero():
		b.lastCameraPanel = now
		lease = b.cameraLease
	default:
		http.Error(w, "Связь прервана. Запусти вращение заново.", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]uint64{"lease": lease})
}

func (b *bench) cameraReady(now time.Time) bool {
	return b.online(now) && b.boardReady && b.servos != nil && b.servos.continuousCamera &&
		b.servos.mask&(1<<cameraChannel) != 0
}

func (b *bench) stopCamera(reason string) {
	b.lastCameraPanel = time.Time{}
	if b.servos != nil && b.servos.continuousCamera {
		if b.servoTargets[cameraChannel] != 0 {
			b.addLog("Камера GPIO18: задана остановка (" + reason + ")")
		}
		b.servoTargets[cameraChannel] = 0
	}
}
