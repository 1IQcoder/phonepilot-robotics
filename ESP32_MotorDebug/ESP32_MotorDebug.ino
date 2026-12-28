#include <Arduino.h>
#include <HTTPClient.h>
#include <WiFi.h>
#include <esp_arduino_version.h>
#include <esp_log.h>
#include <esp_system.h>
#include <freertos/queue.h>
#include <stdarg.h>

#if !defined(CONFIG_IDF_TARGET_ESP32) || ESP_ARDUINO_VERSION_MAJOR < 3
#error Select the original ESP32 Dev Module and esp32 by Espressif Systems 3.x.
#endif

#if __has_include("wifi_config.local.h")
#include "wifi_config.local.h"
#else
#error Copy wifi_config.example.h to wifi_config.local.h and set Wi-Fi, server URL and board key.
#endif

#ifdef DEBUG_BLUETOOTH
#include <BluetoothSerial.h>
#include <mbedtls/md.h>
#if !defined(CONFIG_BT_SPP_ENABLED)
#error Bluetooth Classic SPP requires the original ESP32 with BluetoothSerial support.
#endif
static_assert(sizeof(DEBUG_BOARD_KEY) == 33, "Use the 32-character server board key.");
#endif

constexpr uint8_t kMotorPin = 19;
constexpr uint32_t kFrequencyHz = 100;
constexpr uint8_t kResolutionBits = 14;
constexpr uint16_t kForwardUs = 1320;
constexpr uint16_t NEUTRAL_US = 1400;
constexpr uint16_t kReverseUs = 1480;
constexpr uint32_t kBoardTimeoutMs = 900;
constexpr uint32_t kStartupNeutralMs = 3000;
constexpr uint32_t kWifiStatusIntervalMs = 10000;

// The network task exchanges commands and status. Only the Arduino loop writes PWM.
portMUX_TYPE stateLock = portMUX_INITIALIZER_UNLOCKED;
uint16_t currentPulseUs = NEUTRAL_US;
uint16_t requestedPulseUs = NEUTRAL_US;
uint32_t lastReplyAt = 0;
bool haveReply = false;
bool pwmAvailable = false;
uint32_t startupAt = 0;

struct LogLine { char text[224]; };
QueueHandle_t logQueue = nullptr;
vprintf_like_t serialLogSink = nullptr;
portMUX_TYPE logLock = portMUX_INITIALIZER_UNLOCKED;
unsigned droppedLogs = 0;

void queueLog(const char* message) {
  if (!logQueue) return;
  LogLine line = {};
  snprintf(line.text, sizeof(line.text), "[%lu ms] %s",
           static_cast<unsigned long>(millis()), message);
  if (xQueueSend(logQueue, &line, 0) != pdTRUE) {
    portENTER_CRITICAL(&logLock);
    ++droppedLogs;
    portEXIT_CRITICAL(&logLock);
  }
}

int captureRuntimeLog(const char* format, va_list args) {
  va_list copy;
  va_copy(copy, args);
  char text[192];
  vsnprintf(text, sizeof(text), format, copy);
  va_end(copy);
  queueLog(text);
  return serialLogSink ? serialLogSink(format, args) : 0;
}

void logLine(const char* format, ...) {
  char text[192];
  va_list args;
  va_start(args, format);
  vsnprintf(text, sizeof(text), format, args);
  va_end(args);
  queueLog(text);
  Serial.println(text);
}

uint32_t pulseDuty(uint16_t pulseUs) {
  return static_cast<uint32_t>(
      (static_cast<uint64_t>(pulseUs) * kFrequencyHz * (1UL << kResolutionBits) + 500000ULL) / 1000000ULL);
}

void dropLink() {
  portENTER_CRITICAL(&stateLock);
  haveReply = false;
  requestedPulseUs = NEUTRAL_US;
  portEXIT_CRITICAL(&stateLock);
}

bool parsePulse(String value, uint16_t& pulse) {
  value.trim();
  if (value.length() != 4) return false;
  unsigned result = 0;
  for (size_t i = 0; i < 4; ++i) {
    if (value[i] < '0' || value[i] > '9') return false;
    result = result * 10 + (value[i] - '0');
  }
  if (result < kForwardUs || result > kReverseUs) return false;
  pulse = static_cast<uint16_t>(result);
  return true;
}

void collectLogs(String& pending) {
  if (pending.length() || !logQueue) return;
  unsigned dropped;
  portENTER_CRITICAL(&logLock);
  dropped = droppedLogs;
  droppedLogs = 0;
  portEXIT_CRITICAL(&logLock);
  if (dropped) pending += "[lost log lines while offline: " + String(dropped) + "]\n";
  LogLine line;
  for (unsigned i = 0; i < 24 && xQueueReceive(logQueue, &line, 0) == pdTRUE; ++i) {
    pending += line.text;
    pending += '\n';
  }
}

const char* wifiStatusLabel(wl_status_t status) {
  switch (status) {
    case WL_IDLE_STATUS: return "waiting for connection";
    case WL_NO_SSID_AVAIL: return "network not found";
    case WL_CONNECT_FAILED: return "connection failed";
    case WL_CONNECTION_LOST: return "connection lost";
    case WL_DISCONNECTED: return "disconnected";
    default: return "unknown";
  }
}

#ifndef DEBUG_BLUETOOTH
void networkTask(void*) {
  WiFi.persistent(false);
  WiFi.mode(WIFI_STA);
  WiFi.setAutoReconnect(true);
  WiFi.setSleep(false);
  logLine("Wi-Fi: connecting to SSID \"%s\"", DEBUG_WIFI_SSID);
  WiFi.begin(DEBUG_WIFI_SSID, DEBUG_WIFI_PASSWORD);
  uint32_t lastWifiStatusAt = millis();
  char id[17];
  snprintf(id, sizeof(id), "%08lx%08lx",
           static_cast<unsigned long>(esp_random()), static_cast<unsigned long>(esp_random()));
  String pending;
  pending.reserve(5600);
  bool reset = true;
  bool wifiWasUp = false;
  int lastError = 0;
  for (;;) {
    const wl_status_t wifiStatus = WiFi.status();
    if (wifiStatus != WL_CONNECTED) {
      const uint32_t now = millis();
      if (wifiWasUp) {
        logLine("Wi-Fi: disconnected (%s, status=%d); waiting to reconnect",
                wifiStatusLabel(wifiStatus), static_cast<int>(wifiStatus));
        lastWifiStatusAt = now;
      } else if (now - lastWifiStatusAt >= kWifiStatusIntervalMs) {
        logLine("Wi-Fi: not connected (%s, status=%d)",
                wifiStatusLabel(wifiStatus), static_cast<int>(wifiStatus));
        lastWifiStatusAt = now;
      }
      wifiWasUp = false;
      reset = true;
      dropLink();
      delay(250);
      continue;
    }
    if (!wifiWasUp) {
      logLine("Wi-Fi: connected, IP=%s, RSSI=%ld dBm", WiFi.localIP().toString().c_str(),
              static_cast<long>(WiFi.RSSI()));
    }
    wifiWasUp = true;
    collectLogs(pending);
    uint16_t actual;
    bool ready, hadReply;
    const uint32_t statusAt = millis();
    portENTER_CRITICAL(&stateLock);
    actual = currentPulseUs;
    ready = pwmAvailable && statusAt - startupAt >= kStartupNeutralMs;
    hadReply = haveReply && statusAt - lastReplyAt < kBoardTimeoutMs;
    portEXIT_CRITICAL(&stateLock);
    if (!hadReply) reset = true;

    String url = String(DEBUG_SERVER_URL) + "/api/board?id=" + id + "&pulse=" + String(actual) +
                 "&ready=" + (ready ? "1" : "0") + "&reset=" + (reset ? "1" : "0");
    WiFiClient client;
    HTTPClient http;
    http.setConnectTimeout(400);
    http.setTimeout(400);
    int code = -1;
    uint16_t pulse = NEUTRAL_US;
    bool ok = false;
    const uint32_t sentAt = millis();
    if (http.begin(client, url)) {
      http.addHeader("X-Board-Key", DEBUG_BOARD_KEY);
      http.addHeader("Content-Type", "text/plain");
      code = http.POST(pending);
      if (code == 200) {
        ok = parsePulse(http.getString(), pulse) && millis() - sentAt < kBoardTimeoutMs;
        // On a successful exchange the server has already received these logs.
        pending = "";
      }
      http.end();
    }
    if (ok) {
      portENTER_CRITICAL(&stateLock);
      // A response crossing a local timeout must not restore the previous motion.
      ok = reset || haveReply;
      requestedPulseUs = ready && ok ? pulse : NEUTRAL_US;
      lastReplyAt = sentAt;
      haveReply = ok;
      portEXIT_CRITICAL(&stateLock);
    }
    if (ok) {
      if (reset) logLine("Debug server connected");
      reset = false;
      lastError = 0;
    } else {
      dropLink();
      if (code != lastError) logLine("Debug server exchange failed (HTTP %d)", code);
      lastError = code;
      reset = true;
    }
    delay(ok ? 150 : 300);
  }
}

#else
BluetoothSerial serialBT;

String bluetoothMAC(const String& payload) {
  unsigned char digest[32];
  const auto* info = mbedtls_md_info_from_type(MBEDTLS_MD_SHA256);
  if (!info || mbedtls_md_hmac(info,
      reinterpret_cast<const unsigned char*>(DEBUG_BOARD_KEY), sizeof(DEBUG_BOARD_KEY) - 1,
      reinterpret_cast<const unsigned char*>(payload.c_str()), payload.length(), digest) != 0) {
    return "";
  }
  static const char hex[] = "0123456789abcdef";
  char result[65];
  for (size_t i = 0; i < sizeof(digest); ++i) {
    result[2 * i] = hex[digest[i] >> 4];
    result[2 * i + 1] = hex[digest[i] & 15];
  }
  result[64] = '\0';
  return String(result);
}

bool parseBluetoothReply(const String& line, const char* nonce, uint16_t& pulse) {
  const String prefix = String("PULSE ") + nonce + " ";
  if (line.length() != prefix.length() + 4 + 1 + 64 || !line.startsWith(prefix)) return false;
  const size_t separator = prefix.length() + 4;
  if (line[separator] != ' ') return false;
  const String expected = bluetoothMAC(line.substring(0, separator));
  if (expected.length() != 64) return false;
  unsigned difference = 0;
  for (size_t i = 0; i < 64; ++i) {
    difference |= static_cast<unsigned char>(expected[i] ^ line[separator + 1 + i]);
  }
  return difference == 0 && parsePulse(line.substring(prefix.length(), separator), pulse);
}

bool waitBluetoothReply(const char* nonce, uint32_t sentAt, uint16_t& pulse) {
  String line;
  line.reserve(96);
  bool overflow = false;
  while (serialBT.hasClient() && millis() - sentAt < 550) {
    for (unsigned i = 0; i < 128 && serialBT.available(); ++i) {
      const char c = static_cast<char>(serialBT.read());
      if (c == '\n') {
        if (!overflow && parseBluetoothReply(line, nonce, pulse) && millis() - sentAt < 550) return true;
        line = "";
        overflow = false;
      } else if (c != '\r' && !overflow) {
        if (line.length() < 110) line += c;
        else overflow = true;
      }
    }
    delay(5);
  }
  return false;
}

void networkTask(void*) {
  // Headless SSP. Motor commands still require a signed reply for the current nonce.
  serialBT.enableSSP(false, false);
  serialBT.onConfirmRequest([](uint32_t) { serialBT.confirmReply(true); });
  serialBT.onAuthComplete([](bool success) {
    logLine(success ? "Bluetooth: pairing completed" : "Bluetooth: pairing failed");
  });
  if (!serialBT.begin("PhonePilot-MotorDebug", false, true)) {
    logLine("ERROR: Bluetooth Classic initialization failed");
    vTaskDelete(nullptr);
    return;
  }
  logLine("Bluetooth Classic: PhonePilot-MotorDebug ready for connection");
  bool reset = true;
  bool hadClient = false;
  String pending;
  pending.reserve(5600);
  for (;;) {
    if (!serialBT.hasClient()) {
      if (hadClient) logLine("Bluetooth: disconnected");
      hadClient = false;
      reset = true;
      dropLink();
      delay(100);
      continue;
    }
    if (!hadClient) logLine("Bluetooth: COM client connected");
    hadClient = true;

    const uint32_t now = millis();
    uint16_t actual;
    bool ready, linked;
    portENTER_CRITICAL(&stateLock);
    actual = currentPulseUs;
    ready = pwmAvailable && now - startupAt >= kStartupNeutralMs;
    linked = haveReply && now - lastReplyAt < kBoardTimeoutMs;
    portEXIT_CRITICAL(&stateLock);
    if (!linked) reset = true;

    collectLogs(pending);
    char nonce[17];
    snprintf(nonce, sizeof(nonce), "%08lx%08lx",
             static_cast<unsigned long>(esp_random()), static_cast<unsigned long>(esp_random()));
    const String payload = String("STATE ") + nonce + " " + String(actual) + " " +
                           (ready ? "1" : "0") + " " + (reset ? "1" : "0");
    const String signature = bluetoothMAC(payload);
    const uint32_t sentAt = millis();
    bool sent = signature.length() == 64;
    // Prefix each log line so the bridge can distinguish it from status frames.
    for (unsigned start = 0; sent && start < pending.length();) {
      const int end = pending.indexOf('\n', start);
      const unsigned stop = end < 0 ? pending.length() : static_cast<unsigned>(end);
      const String frame = "LOG " + pending.substring(start, stop) + "\n";
      sent = serialBT.print(frame) == frame.length();
      start = stop + 1;
    }
    const String frame = payload + " " + signature + "\n";
    if (sent) sent = serialBT.print(frame) == frame.length();
    uint16_t pulse = NEUTRAL_US;
    bool ok = sent && waitBluetoothReply(nonce, sentAt, pulse);
    if (ok) {
      portENTER_CRITICAL(&stateLock);
      ok = reset || haveReply;
      requestedPulseUs = ready && ok ? pulse : NEUTRAL_US;
      lastReplyAt = sentAt;
      haveReply = ok;
      portEXIT_CRITICAL(&stateLock);
    }
    if (ok) {
      pending = "";
      if (reset) logLine("Bluetooth: authenticated debug server connected");
      reset = false;
    } else {
      if (!reset) logLine("Bluetooth: lost authenticated reply");
      dropLink();
      reset = true;
    }
    delay(ok ? 150 : 300);
  }
}
#endif

void setup() {
  Serial.begin(115200);
  logQueue = xQueueCreate(96, sizeof(LogLine));
  if (logQueue) serialLogSink = esp_log_set_vprintf(captureRuntimeLog);
  digitalWrite(kMotorPin, LOW);
  pinMode(kMotorPin, OUTPUT);
  pwmAvailable = ledcSetClockSource(LEDC_USE_APB_CLK) &&
                 ledcAttach(kMotorPin, kFrequencyHz, kResolutionBits) &&
                 ledcWrite(kMotorPin, pulseDuty(NEUTRAL_US));
  startupAt = millis();
  logLine("BOOT reset=%d PWM GPIO19 100 Hz, neutral=%u us, ready=%u",
          static_cast<int>(esp_reset_reason()), static_cast<unsigned>(NEUTRAL_US),
          static_cast<unsigned>(pwmAvailable));
  if (!pwmAvailable) logLine("ERROR: PWM setup failed");
  if (!logQueue) logLine("ERROR: unable to allocate the log buffer");
  if (xTaskCreate(networkTask, "debug-net", 8192, nullptr, 1, nullptr) != pdPASS) {
    logLine("ERROR: unable to start the network task");
  }
}

void loop() {
  bool ready, linked;
  uint16_t target;
  portENTER_CRITICAL(&stateLock);
  const uint32_t now = millis();
  ready = pwmAvailable;
  linked = haveReply && now - lastReplyAt < kBoardTimeoutMs;
  if (!linked) haveReply = false;
  target = linked ? requestedPulseUs : NEUTRAL_US;
  const uint16_t previous = currentPulseUs;
  portEXIT_CRITICAL(&stateLock);

  static bool wasLinked = false;
  if (wasLinked && !linked) logLine("Link lost: requesting neutral");
  wasLinked = linked;
  if (ready && target != previous) {
    if (ledcWrite(kMotorPin, pulseDuty(target))) {
      portENTER_CRITICAL(&stateLock);
      currentPulseUs = target;
      portEXIT_CRITICAL(&stateLock);
      logLine("PWM applied: currentPulseUs=%u us", static_cast<unsigned>(target));
    } else {
      const bool wroteNeutral = ledcWrite(kMotorPin, pulseDuty(NEUTRAL_US));
      portENTER_CRITICAL(&stateLock);
      pwmAvailable = false;
      if (wroteNeutral) currentPulseUs = NEUTRAL_US;
      portEXIT_CRITICAL(&stateLock);
      logLine("ERROR: PWM write failed, neutral write=%u", static_cast<unsigned>(wroteNeutral));
    }
  }
  static uint32_t lastReportAt = 0;
  if (now - lastReportAt >= 1000) {
    lastReportAt = now;
    portENTER_CRITICAL(&stateLock);
    const uint16_t actual = currentPulseUs;
    ready = pwmAvailable;
    portEXIT_CRITICAL(&stateLock);
    logLine("PWM: currentPulseUs=%u us ready=%u", static_cast<unsigned>(actual), static_cast<unsigned>(ready));
  }
  delay(1);
}
