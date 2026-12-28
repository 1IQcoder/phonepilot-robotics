package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
)

func (b *bench) phoneExchange(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || (!ip.IsPrivate() && !ip.IsLoopback()) {
		http.Error(w, "Phone bridge requires a local network", http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bluetoothBatchLimit+513))
	if err != nil {
		http.Error(w, "Invalid bridge request size", http.StatusBadRequest)
		return
	}
	frame, logs, ok := strings.Cut(string(body), "\n")
	if !ok || len(frame) > 512 || len(logs) > bluetoothBatchLimit {
		http.Error(w, "Invalid bridge request", http.StatusBadRequest)
		return
	}
	reply, err := b.bluetoothReply("Phone:"+host, "Телефон по Wi-Fi, ESP32 по Bluetooth", frame, logs, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, reply)
}
