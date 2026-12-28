#include <Arduino.h>
#include <stdlib.h>

constexpr uint8_t kServoPin = 23;
constexpr uint32_t kFrequencyHz = 50;
constexpr uint8_t kResolutionBits = 16;
constexpr uint32_t kPeriodUs = 1000000 / kFrequencyHz;
constexpr uint32_t kDutySteps = 1UL << kResolutionBits;

constexpr uint16_t kStartPulseUs = 1500;
static_assert(kStartPulseUs < kPeriodUs);

uint16_t currentPulseUs = kStartPulseUs;
bool pwmReady = false;

bool setPulse(uint16_t pulseUs) {
  const uint32_t duty = (pulseUs * kDutySteps + kPeriodUs / 2) / kPeriodUs;
  if (!ledcWrite(kServoPin, duty)) return false;
  currentPulseUs = pulseUs;
  return true;
}

void printPulse() {
  const uint32_t duty = ledcRead(kServoPin);
  const uint32_t pulseUs = (duty * kPeriodUs + kDutySteps / 2) / kDutySteps;
  Serial.printf("GPIO%u currentPulseUs=%u us | LEDC=%u us\n",
                static_cast<unsigned>(kServoPin), static_cast<unsigned>(currentPulseUs),
                static_cast<unsigned>(pulseUs));
}

void setup() {
  Serial.begin(115200);
  pwmReady = ledcAttach(kServoPin, kFrequencyHz, kResolutionBits) && setPulse(kStartPulseUs);
  if (!pwmReady) {
    Serial.println("ERROR: servo PWM initialization failed");
    return;
  }
  Serial.printf("Startup: GPIO%u, %u Hz, %u us\n", static_cast<unsigned>(kServoPin),
                static_cast<unsigned>(kFrequencyHz), static_cast<unsigned>(kStartPulseUs));
  Serial.println("Enter a pulse in whole microseconds and press Enter.");
}

void loop() {
  if (!pwmReady) {
    delay(100);
    return;
  }

  static char input[16];
  static size_t length = 0;
  static bool invalidInput = false;
  while (Serial.available()) {
    const char ch = static_cast<char>(Serial.read());
    if (ch == '\n' || ch == '\r') {
      if (length == 0 && !invalidInput) continue;
      input[length] = '\0';
      const long pulseUs = strtol(input, nullptr, 10);
      if (invalidInput) {
        Serial.println("Enter a whole number of microseconds. PWM unchanged.");
      } else if (pulseUs >= static_cast<long>(kPeriodUs)) {
        Serial.printf("Pulse must be shorter than the PWM period (%u us). PWM unchanged.\n",
                      static_cast<unsigned>(kPeriodUs));
      } else if (!setPulse(static_cast<uint16_t>(pulseUs))) {
        Serial.println("ERROR: servo PWM write failed");
      } else {
        Serial.printf("Accepted: %u us\n", static_cast<unsigned>(currentPulseUs));
      }
      length = 0;
      invalidInput = false;
    } else if (ch >= '0' && ch <= '9' && length < sizeof(input) - 1) {
      input[length++] = ch;
    } else {
      invalidInput = true;
    }
  }

  static uint32_t lastReportAt = 0;
  const uint32_t now = millis();
  if (now - lastReportAt >= 1000) {
    lastReportAt = now;
    printPulse();
  }
  delay(1);
}
