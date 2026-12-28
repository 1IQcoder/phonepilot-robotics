package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed index.html
var page []byte

const (
	port         = "8090"
	forward      = 1320
	neutral      = 1400
	reverse      = 1480
	boardTimeout = 1500 * time.Millisecond
	panelTimeout = 1200 * time.Millisecond
	logLimit     = 400
)

type logEntry struct {
	ID   uint64 `json:"id"`
	Text string `json:"text"`
}

type bench struct {
	mu              sync.Mutex
	key             string
	boardID         string
	lastBoard       time.Time
	boardReady      bool
	actual          int
	requested       int
	lease           uint64
	lastPanel       time.Time
	logs            []logEntry
	logID           uint64
	servos          *servoState
	servoTargets    [3]int
	cameraLease     uint64
	lastCameraPanel time.Time
}

func (b *bench) online(now time.Time) bool { return now.Sub(b.lastBoard) < boardTimeout }

func (b *bench) stop() {
	b.requested = neutral
	b.lastPanel = time.Time{}
}

func (b *bench) expire(now time.Time) {
	if !b.online(now) || !b.boardReady || now.Sub(b.lastPanel) >= panelTimeout {
		b.stop()
	}
	if !b.cameraReady(now) {
		b.stopCamera("плата или выход PWM недоступны")
	} else if now.Sub(b.lastCameraPanel) >= panelTimeout {
		b.stopCamera("панель перестала подтверждать команду")
	}
}

func (b *bench) addLog(text string) {
	b.logID++
	if len(b.logs) == logLimit {
		copy(b.logs, b.logs[1:])
		b.logs = b.logs[:logLimit-1]
	}
	b.logs = append(b.logs, logEntry{b.logID, time.Now().Format("15:04:05") + "  " + text})
}

func withinRange(pulse int) bool { return pulse >= forward && pulse <= reverse }

func (b *bench) exchange(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Board-Key")), []byte(b.key)) != 1 {
		http.Error(w, "wrong board key", http.StatusUnauthorized)
		return
	}
	args := r.URL.Query()
	id := args.Get("id")
	pulse, err := strconv.Atoi(args.Get("pulse"))
	ready, reset := args.Get("ready"), args.Get("reset")
	if err != nil || !withinRange(pulse) || len(id) < 8 || len(id) > 32 ||
		(ready != "0" && ready != "1") || (reset != "0" && reset != "1") {
		http.Error(w, "invalid board status", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if err != nil {
		http.Error(w, "log batch too large or unreadable", http.StatusBadRequest)
		return
	}
	var servos *servoState
	frontPercent := r.URL.Path == "/api/board/front-steering"
	if frontPercent || args.Has("servos") {
		continuous := args.Get("cameraMode") == "continuous"
		fullRange := frontPercent || args.Get("servoRange") == "180" || continuous
		servos = parseServoState(strings.Split(args.Get("servos"), ","), fullRange, continuous, frontPercent)
		if servos == nil {
			http.Error(w, "invalid servo status", http.StatusBadRequest)
			return
		}
	}
	requested, targets, ok := b.updateBoard(id, r.RemoteAddr, pulse, ready == "1", reset == "1", string(body), servos)
	if !ok {
		http.Error(w, "another board is connected", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, commandPayload(requested, targets, servos != nil))
}

func (b *bench) updateBoard(id, link string, pulse int, ready, reset bool, logs string, servos *servoState) (int, [3]int, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.expire(now)
	if b.online(now) && b.boardID != id {
		return neutral, [3]int{}, false
	}
	modeChanged := (b.servos != nil && b.servos.continuousCamera) != (servos != nil && servos.continuousCamera)
	modeChanged = modeChanged || (b.servos != nil && b.servos.frontPercent) != (servos != nil && servos.frontPercent)
	if b.boardID != id || !b.online(now) || reset || !ready || modeChanged {
		b.stop()
		b.stopCamera("плата начала новый сеанс или не готова")
		b.servoTargets = [3]int{servoCenter, servoCenter, servoCenter}
		if servos != nil {
			if servos.frontPercent {
				b.servoTargets[frontChannel] = servos.angles[frontChannel]
			}
			if servos.continuousCamera {
				b.servoTargets[cameraChannel] = 0
			} else {
				b.servoTargets[cameraChannel] = servos.angles[cameraChannel]
			}
		}
	}
	if b.boardID != id || !b.online(now) {
		b.addLog("ESP32 подключена (" + link + ")")
	}
	b.boardID, b.lastBoard, b.boardReady, b.actual = id, now, ready, pulse
	b.servos = servos
	if !b.cameraReady(now) {
		b.stopCamera("плата или выход PWM недоступны")
	}
	for _, line := range strings.Split(logs, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			b.addLog(line)
		}
	}
	return b.requested, b.servoTargets, true
}

func localPanel(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() || (r.Host != "localhost:"+port && r.Host != "127.0.0.1:"+port) {
		http.Error(w, "open the panel on the laptop at http://localhost:"+port, http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost && (r.Header.Get("X-PhonePilot") != "1" ||
		r.Header.Get("Origin") != "http://"+r.Host) {
		http.Error(w, "invalid panel origin", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	next(w, r)
}

func (b *bench) state(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.expire(now)
	after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
	// A browser reloads the log cursor if the server has restarted.
	if after > b.logID {
		after = 0
	}
	entries := make([]logEntry, 0)
	for _, entry := range b.logs {
		if entry.ID > after {
			entries = append(entries, entry)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"online": b.online(now), "ready": b.online(now) && b.boardReady,
		"currentPulseUs": b.actual, "requested": b.requested,
		"forward": forward, "neutral": neutral, "reverse": reverse,
		"logs": entries, "lastLogId": b.logID,
		"servos": b.panelServos(now),
	})
}

func (b *bench) command(w http.ResponseWriter, r *http.Request) {
	var cmd struct {
		Pulse *int   `json:"currentPulseUs"`
		Lease uint64 `json:"lease"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256))
	if err := dec.Decode(&cmd); err != nil || dec.Decode(new(any)) != io.EOF {
		http.Error(w, "Неверная команда", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.expire(now)
	if cmd.Pulse == nil {
		if cmd.Lease == b.lease && !b.lastPanel.IsZero() {
			b.lastPanel = now
		} else {
			http.Error(w, "Связь прервана. Отправь новую команду.", http.StatusConflict)
			return
		}
	} else if *cmd.Pulse == neutral {
		b.stop()
	} else if !withinRange(*cmd.Pulse) {
		http.Error(w, "Допустимый диапазон 1320–1480 мкс", http.StatusBadRequest)
		return
	} else if !b.online(now) || !b.boardReady {
		http.Error(w, "ESP32 ещё не готова", http.StatusConflict)
		return
	} else {
		b.lease++
		b.requested, b.lastPanel = *cmd.Pulse, now
	}
	w.Header().Set("Content-Type", "application/json")
	lease := b.lease
	if b.lastPanel.IsZero() {
		lease = 0
	}
	json.NewEncoder(w).Encode(map[string]uint64{"lease": lease})
}

func boardKey() (string, error) {
	const path = "board-key.local.txt"
	contents, err := os.ReadFile(path)
	if err == nil {
		key := strings.TrimSpace(string(contents))
		if _, err := hex.DecodeString(key); err != nil || len(key) != 32 {
			return "", fmt.Errorf("%s must contain a 32-character hex key", path)
		}
		return key, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	key := hex.EncodeToString(random[:])
	return key, os.WriteFile(path, []byte(key+"\n"), 0600)
}

func main() {
	bluetoothPort := flag.String("bt", "", "Windows outgoing Bluetooth COM port, e.g. COM7")
	flag.Parse()
	key, err := boardKey()
	if err != nil {
		log.Fatal(err)
	}
	b := &bench{key: key, requested: neutral, actual: neutral}
	mux := http.NewServeMux()
	panel := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { localPanel(w, r, fn) }
	}
	mux.HandleFunc("GET /{$}", panel(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	}))
	mux.HandleFunc("GET /api/state", panel(b.state))
	mux.HandleFunc("POST /api/command", panel(b.command))
	mux.HandleFunc("POST /api/servo", panel(b.servoCommand))
	mux.HandleFunc("POST /api/camera", panel(b.cameraCommand))
	addr := "0.0.0.0:" + port
	if *bluetoothPort == "" {
		mux.HandleFunc("POST /api/board", b.exchange)
		mux.HandleFunc("POST /api/board/front-steering", b.exchange)
		mux.HandleFunc("POST /api/phone-bridge", b.phoneExchange)
	} else {
		addr = "127.0.0.1:" + port
		if err := startBluetooth(b, *bluetoothPort); err != nil {
			log.Fatal(err)
		}
	}
	srv := &http.Server{
		Addr: addr, Handler: mux, ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, IdleTimeout: 5 * time.Second,
	}
	log.Println("Panel: http://localhost:" + port)
	if *bluetoothPort == "" {
		addresses, _ := net.InterfaceAddrs()
		for _, address := range addresses {
			if ip, _, err := net.ParseCIDR(address.String()); err == nil && ip.To4() != nil && ip.IsPrivate() {
				log.Printf("Candidate DEBUG_SERVER_URL: http://%s:%s", ip, port)
			}
		}
	}
	log.Fatal(srv.ListenAndServe())
}
