#include <Arduino.h>

constexpr uint8_t kServoPin = 23;
constexpr uint32_t kFrequencyHz = 50;
constexpr uint8_t kResolutionBits = 16;
constexpr uint32_t kPeriodUs = 1000000 / kFrequencyHz;
constexpr uint32_t kDutySteps = 1UL << kResolutionBits;

// Calibration points measured by the user on the front steering mechanism.
constexpr uint16_t kRightUs = 2150;
constexpr uint16_t kCenterUs = 1750;
constexpr uint16_t kLeftUs = 1250;
constexpr uint8_t kCenterPercent = 50;
constexpr uint8_t kLeftPercent = 100;

uint8_t currentPercent = kCenterPercent;
uint16_t currentPulseUs = kCenterUs;
bool pwmReady = false;

bool setSteering(uint8_t percent) {
  // Interpolate separately on each side to preserve the measured center.
  const uint16_t pulseUs = percent <= kCenterPercent
      ? kRightUs - (kRightUs - kCenterUs) * percent / kCenterPercent
      : kCenterUs - (kCenterUs - kLeftUs) * (percent - kCenterPercent) / (kLeftPercent - kCenterPercent);
  const uint32_t duty = (pulseUs * kDutySteps + kPeriodUs / 2) / kPeriodUs;
  if (!ledcWrite(kServoPin, duty)) return false;
  currentPercent = percent;
  currentPulseUs = pulseUs;
  return true;
}

void printSteering() {
  Serial.printf("GPIO%u steering=%u%% | PWM=%u us\n", static_cast<unsigned>(kServoPin),
                static_cast<unsigned>(currentPercent), static_cast<unsigned>(currentPulseUs));
}

void setup() {
  Serial.begin(115200);
  pwmReady = ledcAttach(kServoPin, kFrequencyHz, kResolutionBits) && setSteering(kCenterPercent);
  if (!pwmReady) {
    Serial.println("ERROR: servo PWM initialization failed");
    return;
  }
  Serial.println("Enter a whole percent from 0 to 100. Right=0, center=50, left=100.");
  printSteering();
}

void loop() {
  if (!pwmReady) {
    delay(100);
    return;
  }

  static unsigned percent = 0;
  static bool hasDigits = false;
  static bool invalidInput = false;
  while (Serial.available()) {
    const char ch = static_cast<char>(Serial.read());
    if (ch == '\n' || ch == '\r') {
      if (invalidInput) {
        Serial.println("Enter a whole percent from 0 to 100. PWM unchanged.");
      } else if (hasDigits) {
        if (setSteering(static_cast<uint8_t>(percent))) printSteering();
        else Serial.println("ERROR: servo PWM write failed");
      }
      percent = 0;
      hasDigits = false;
      invalidInput = false;
    } else if (!invalidInput) {
      if (ch >= '0' && ch <= '9') {
        hasDigits = true;
        percent = percent * 10 + (ch - '0');
        invalidInput = percent > kLeftPercent;
      } else {
        invalidInput = true;
      }
    }
  }

  static uint32_t lastReportAt = 0;
  const uint32_t now = millis();
  if (now - lastReportAt >= 1000) {
    lastReportAt = now;
    printSteering();
  }
  delay(1);
}
