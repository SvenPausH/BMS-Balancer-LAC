// BMS-Gateway: reiner Uebersetzer zwischen RS485/Bluetooth und WLAN.
//
// Der ESP32 kennt weder das BMS- noch das Neey-Protokoll. Er reicht nur Bytes
// durch, alles andere macht das Go-Programm.
//
//   TCP 2485  RS485 transparent (immer nur ein Client gleichzeitig)
//   TCP 2486  Bluetooth, einfaches Zeilenprotokoll (siehe bleHandleLine)
//   HTTP 80   Statusseite, Einstellungen, Firmware-Update
//
// Ist ein Schluessel eingestellt, beginnt jede Verbindung zu 2485 und 2486 mit
//   ESP32: AUTH <zufallszahl>      Client: AUTH <hmac>      ESP32: OK
// hmac = HMAC-SHA256(schluessel, "<zufallszahl>:<port>") als Hex.

#include <Arduino.h>
#include <ESPmDNS.h>
#include <NimBLEDevice.h>
#include <Preferences.h>
#include <Update.h>
#include <WebServer.h>
#include <WiFi.h>
#include <esp_heap_caps.h>
#include <esp_ota_ops.h>
#include <esp_task_wdt.h>
#include <esp_timer.h>
#include <lwip/sockets.h>
#include <mbedtls/md.h>

static const char *FW_VERSION = "0.1.5";
static const uint16_t PORT_RS485 = 2485;
static const uint16_t PORT_BLE = 2486;
static const char *DEFAULT_PASSWORD = "bmsgateway";
static const uint32_t WDT_SECONDS = 90;
static const uint32_t AP_FALLBACK_MS = 60UL * 1000;
static const uint32_t WIFI_REBOOT_MS = 15UL * 60 * 1000;
static const uint32_t WIFI_REFRESH_MS = 15UL * 60 * 1000;
static const uint32_t TRIAL_OK_MS = 60UL * 1000;
static const uint32_t TRIAL_FAIL_MS = 5UL * 60 * 1000;
static const uint32_t MIN_HEAP_BLOCK = 10 * 1024;
static const uint8_t BUTTON_PIN = 0;

// ------------------------------------------------------------------ Neustarts

// Steht im RTC-Speicher: uebersteht Neustarts, aber keinen Stromausfall. So
// muss dafuer nichts in den Flash geschrieben werden.
enum Why : uint32_t { WHY_NONE, WHY_SETTINGS, WHY_UPDATE, WHY_WIFI, WHY_HEAP, WHY_BLE, WHY_TRIAL, WHY_BUTTON };
struct RestartLog {
  uint32_t magic, count, why;
};
static RTC_NOINIT_ATTR RestartLog restartLog;
static const uint32_t RESTART_MAGIC = 0x424D5347;
static uint32_t lastWhy = WHY_NONE;

static void restartInit() {
  if (restartLog.magic != RESTART_MAGIC || esp_reset_reason() == ESP_RST_POWERON) {
    restartLog.magic = RESTART_MAGIC;
    restartLog.count = 0;
  } else {
    restartLog.count++;
    lastWhy = restartLog.why;
  }
  restartLog.why = WHY_NONE;
}

static void restartNow(Why why) {
  restartLog.why = why;
  Serial.printf("Neustart, Grund %u\n", (unsigned)why);
  Serial.flush();
  ESP.restart();
}

static const char *restartText() {
  switch (lastWhy) {
    case WHY_SETTINGS: return "neue Einstellungen";
    case WHY_UPDATE: return "Update";
    case WHY_WIFI: return "WLAN zu lange weg";
    case WHY_HEAP: return "Speicher zu knapp";
    case WHY_BLE: return "Bluetooth hing";
    case WHY_TRIAL: return "neue Firmware ohne WLAN, zur&uuml;ck zur alten";
    case WHY_BUTTON: return "Einstellungen per Taster gel&ouml;scht";
  }
  switch (esp_reset_reason()) {
    case ESP_RST_POWERON: return "Strom eingeschaltet";
    case ESP_RST_BROWNOUT: return "Unterspannung";
    case ESP_RST_PANIC: return "Absturz";
    case ESP_RST_INT_WDT:
    case ESP_RST_TASK_WDT:
    case ESP_RST_WDT: return "Watchdog";
    default: return "unbekannt";
  }
}

// millis() laeuft nach 49 Tagen ueber, das hier nicht.
static uint32_t uptimeSeconds() { return esp_timer_get_time() / 1000000; }

// Der groesste zusammenhaengende Block zeigt Fragmentierung, der freie
// Speicher allein nicht.
static uint32_t largestBlock() {
  return heap_caps_get_largest_free_block(MALLOC_CAP_INTERNAL | MALLOC_CAP_8BIT);
}
static uint32_t minBlock = UINT32_MAX;

static void heapLoop() {
  static uint32_t last = 0;
  static uint8_t low = 0;
  if (millis() - last < 5000) return;
  last = millis();
  uint32_t block = largestBlock();
  minBlock = min(minBlock, block);
  low = block < MIN_HEAP_BLOCK ? low + 1 : 0;
  // Eine Minute lang zu knapp: geordnet neu starten statt haengen zu bleiben.
  if (low >= 12) restartNow(WHY_HEAP);
}

// ------------------------------------------------------- Firmware auf Probe

// Nach einem Update laeuft die neue Firmware auf Probe. Startet der Chip neu,
// bevor sie bestaetigt ist, nimmt der Bootloader wieder die alte.
extern "C" bool verifyRollbackLater() { return true; }

static bool onTrial = false;

static void trialInit() {
  esp_ota_img_states_t state;
  onTrial = esp_ota_get_state_partition(esp_ota_get_running_partition(), &state) == ESP_OK &&
            state == ESP_OTA_IMG_PENDING_VERIFY;
}

static void trialPassed() {
  if (!onTrial) return;
  if (esp_ota_mark_app_valid_cancel_rollback() == ESP_OK) onTrial = false;
}

// ---------------------------------------------------------------- Einstellungen

struct Settings {
  String ssid, wifiPass, host, devPass, key;
  uint8_t rxPin, txPin;
  uint32_t baud;
} cfg;

static Preferences prefs;

static void loadSettings() {
  // Nur lesend: im Betrieb wird nichts in den Flash geschrieben.
  prefs.begin("gateway", true);
  cfg.ssid = prefs.getString("ssid", "");
  cfg.wifiPass = prefs.getString("wpass", "");
  cfg.host = prefs.getString("host", "bms-gateway");
  cfg.devPass = prefs.getString("dpass", DEFAULT_PASSWORD);
  cfg.key = prefs.getString("key", "");
  // Gleiche Pins wie die erste serielle Schnittstelle der BSC-Firmware.
  cfg.rxPin = prefs.getUChar("rx", 16);
  cfg.txPin = prefs.getUChar("tx", 17);
  cfg.baud = prefs.getUInt("baud", 9600);
  prefs.end();
}

// Schreibt die Einstellungen und liest sie zur Kontrolle zurueck.
static bool saveSettings() {
  if (!prefs.begin("gateway", false)) return false;
  prefs.putString("ssid", cfg.ssid);
  prefs.putString("wpass", cfg.wifiPass);
  prefs.putString("host", cfg.host);
  prefs.putString("dpass", cfg.devPass);
  prefs.putString("key", cfg.key);
  prefs.putUChar("rx", cfg.rxPin);
  prefs.putUChar("tx", cfg.txPin);
  prefs.putUInt("baud", cfg.baud);
  bool ok = prefs.getString("ssid", "") == cfg.ssid && prefs.getString("wpass", "") == cfg.wifiPass &&
            prefs.getString("host", "") == cfg.host && prefs.getString("dpass", "") == cfg.devPass &&
            prefs.getString("key", "") == cfg.key && prefs.getUChar("rx", 0) == cfg.rxPin &&
            prefs.getUChar("tx", 0) == cfg.txPin && prefs.getUInt("baud", 0) == cfg.baud;
  prefs.end();
  return ok;
}

static bool usablePin(int pin, bool output) {
  switch (pin) {
    case 4: case 5: case 13: case 14: case 16: case 17: case 18: case 19:
    case 21: case 22: case 23: case 25: case 26: case 27: case 32: case 33:
      return true;
    case 34: case 35: case 36: case 39:
      return !output;  // nur Eingaenge
    default:
      return false;  // Flash, Boot-Pins, USB-Seriell
  }
}

// Erkennt abgebrochene Verbindungen nach rund 25 Sekunden, damit ein
// verschwundener Client den Port nicht dauerhaft belegt.
static void enableKeepalive(WiFiClient &client) {
  int on = 1, idle = 10, interval = 5, count = 3, fd = client.fd();
  if (fd < 0) return;
  setsockopt(fd, SOL_SOCKET, SO_KEEPALIVE, &on, sizeof(on));
  setsockopt(fd, IPPROTO_TCP, TCP_KEEPIDLE, &idle, sizeof(idle));
  setsockopt(fd, IPPROTO_TCP, TCP_KEEPINTVL, &interval, sizeof(interval));
  setsockopt(fd, IPPROTO_TCP, TCP_KEEPCNT, &count, sizeof(count));
}

// ------------------------------------------------------------------- Schluessel

static String toHex(const uint8_t *data, size_t len) {
  static const char *digits = "0123456789abcdef";
  String out;
  out.reserve(len * 2);
  for (size_t i = 0; i < len; i++) {
    out += digits[data[i] >> 4];
    out += digits[data[i] & 15];
  }
  return out;
}

// Prueft einen neuen Client. Der Schluessel selbst geht nie durchs Netz.
static bool clientAllowed(WiFiClient &client, uint16_t port) {
  if (!cfg.key.length()) return true;
  uint8_t random[16], mac[32];
  esp_fill_random(random, sizeof(random));
  String nonce = toHex(random, sizeof(random));
  client.print("AUTH " + nonce + "\n");
  String line;
  for (uint32_t start = millis(); millis() - start < 1500 && line.length() < 80;) {
    if (!client.available()) {
      if (!client.connected()) return false;
      delay(2);
      continue;
    }
    char c = client.read();
    if (c == '\n') break;
    line += c;
  }
  String message = nonce + ":" + String(port);
  if (mbedtls_md_hmac(mbedtls_md_info_from_type(MBEDTLS_MD_SHA256), (const uint8_t *)cfg.key.c_str(),
                      cfg.key.length(), (const uint8_t *)message.c_str(), message.length(), mac) != 0)
    return false;
  String want = "AUTH " + toHex(mac, sizeof(mac));
  uint8_t diff = line.length() != want.length();
  for (unsigned int i = 0; i < want.length() && i < line.length(); i++) diff |= line[i] ^ want[i];
  client.print(diff ? "DENIED\n" : "OK\n");
  return diff == 0;
}

// ----------------------------------------------------------------------- RS485

static HardwareSerial &rs485 = Serial2;
static WiFiServer rs485Server(PORT_RS485, 2);
static WiFiClient rs485Client;
static uint64_t rs485Tx = 0, rs485Rx = 0;

static void rs485Loop() {
  if (rs485Server.hasClient()) {
    WiFiClient incoming = rs485Server.available();
    if (rs485Client && rs485Client.connected()) {
      incoming.stop();  // belegt: am Bus darf nur einer fragen
    } else if (!clientAllowed(incoming, PORT_RS485)) {
      incoming.stop();
    } else {
      rs485Client.stop();
      rs485Client = incoming;
      rs485Client.setNoDelay(true);
      enableKeepalive(rs485Client);
      while (rs485.available()) rs485.read();
    }
  }

  uint8_t buf[256];
  if (rs485Client && rs485Client.connected()) {
    int n = rs485Client.available();
    if (n > 0) {
      n = rs485Client.read(buf, min(n, (int)sizeof(buf)));
      if (n > 0) {
        rs485.write(buf, n);
        rs485Tx += n;
      }
    }
  }
  int n = rs485.available();
  if (n > 0) {
    n = rs485.readBytes(buf, min(n, (int)sizeof(buf)));
    rs485Rx += n;
    if (rs485Client && rs485Client.connected()) rs485Client.write(buf, n);
  }
}

// ------------------------------------------------------------------- Bluetooth
//
// Befehle vom Go-Programm (je eine Zeile):
//   INFO                  Antwort: INFO fw=.. uptime=.. heap=.. block=.. rssi=.. usw.
//   SCAN <sekunden>       Antwort: DEV <mac> <adresstyp> <rssi> <name> ..., SCANEND
//   CONN <mac> <typ>      Antwort: CONNECTED oder ERR <text>
//   TX <hex>              schreibt auf Characteristic FFE1; bei Fehler ERR <text>
//   DISC                  Antwort: DISCONNECTED
// Unaufgefordert: RX <hex> (Benachrichtigung), DISCONNECTED (Verbindung weg)

struct BleChunk {
  uint16_t len;
  uint8_t data[250];
};

static WiFiServer bleServer(PORT_BLE, 2);
static WiFiClient bleTcp;
static QueueHandle_t bleQueue;
static NimBLEClient *bleClient = nullptr;
static NimBLERemoteCharacteristic *bleChar = nullptr;
static volatile bool bleLost = false;
static volatile bool bleLinkEnded = true;  // die Funkverbindung ist wirklich beendet
static volatile bool bleTcpConnected = false;
static volatile uint32_t bleTcpPeer = 0;  // IP des Go-Programms, fuer die Statusseite
static volatile bool neeyConnected = false;
static volatile uint32_t bleDropped = 0;

class ClientEvents : public NimBLEClientCallbacks {
  void onDisconnect(NimBLEClient *, int) override {
    bleLost = true;
    bleLinkEnded = true;
  }
};
static ClientEvents clientEvents;

static void onNotify(NimBLERemoteCharacteristic *, uint8_t *data, size_t len, bool) {
  BleChunk chunk;
  while (len > 0) {
    chunk.len = min(len, sizeof(chunk.data));
    memcpy(chunk.data, data, chunk.len);
    if (xQueueSend(bleQueue, &chunk, 0) != pdTRUE) bleDropped++;
    data += chunk.len;
    len -= chunk.len;
  }
}

static void bleReply(String line) {
  line += '\n';
  if (bleTcp && bleTcp.connected()) bleTcp.print(line);
}

static void bleForward() {
  static const char *digits = "0123456789abcdef";
  BleChunk chunk;
  // Laeuft staendig, deshalb fester Puffer statt String.
  static char line[3 + 2 * sizeof(chunk.data) + 1];
  while (xQueueReceive(bleQueue, &chunk, 0) == pdTRUE) {
    size_t n = 0;
    line[n++] = 'R';
    line[n++] = 'X';
    line[n++] = ' ';
    for (uint16_t i = 0; i < chunk.len; i++) {
      line[n++] = digits[chunk.data[i] >> 4];
      line[n++] = digits[chunk.data[i] & 15];
    }
    line[n++] = '\n';
    if (bleTcp && bleTcp.connected()) bleTcp.write((const uint8_t *)line, n);
  }
}

static void bleDisconnect() {
  bleChar = nullptr;
  if (bleClient && bleClient->isConnected()) {
    // isConnected() ist seit NimBLE 2.5 schon falsch, wenn die Trennung erst
    // beginnt. Eine neue Verbindung wuerde dann abgelehnt.
    bleLinkEnded = false;
    bleClient->disconnect();
    for (int i = 0; i < 600 && !bleLinkEnded; i++) vTaskDelay(pdMS_TO_TICKS(10));
    vTaskDelay(pdMS_TO_TICKS(50));
    // Kommt das Ende der Verbindung mehrmals nicht an, haengt der Funkteil.
    static uint8_t stuck = 0;
    stuck = bleLinkEnded ? 0 : stuck + 1;
    if (stuck >= 3) restartNow(WHY_BLE);
  }
  bleLost = false;
  xQueueReset(bleQueue);
}

static void bleScan(int seconds) {
  NimBLEScan *scan = NimBLEDevice::getScan();
  scan->setActiveScan(true);
  scan->setInterval(100);
  scan->setWindow(50);  // halbe Zeit bleibt frei fuers WLAN
  scan->setMaxResults(60);
  NimBLEScanResults results = scan->getResults(constrain(seconds, 1, 15) * 1000, false);
  for (int i = 0; i < results.getCount(); i++) {
    const NimBLEAdvertisedDevice *dev = results.getDevice(i);
    String name = dev->getName().c_str();
    for (unsigned int c = 0; c < name.length(); c++)
      if ((uint8_t)name[c] < 32) name[c] = ' ';
    bleReply("DEV " + String(dev->getAddress().toString().c_str()) + " " +
             String(dev->getAddress().getType()) + " " + String(dev->getRSSI()) + " " + name);
  }
  scan->clearResults();
  bleReply("SCANEND");
}

static void bleConnect(const String &mac, int type) {
  bleDisconnect();
  if (!bleClient) {
    bleClient = NimBLEDevice::createClient();
    if (!bleClient) return bleReply("ERR kein Bluetooth-Client");
    bleClient->setClientCallbacks(&clientEvents, false);
    bleClient->setConnectTimeout(8000);
  }
  if (!bleClient->connect(NimBLEAddress(std::string(mac.c_str()), type)))
    return bleReply("ERR nicht erreichbar, Code " + String(bleClient->getLastError()));
  NimBLERemoteService *service = bleClient->getService("FFE0");
  NimBLERemoteCharacteristic *chr = service ? service->getCharacteristic("FFE1") : nullptr;
  if (!chr || !chr->canNotify()) {
    bleDisconnect();
    return bleReply("ERR kein Neey (Dienst FFE0/FFE1 fehlt)");
  }
  if (!chr->subscribe(true, onNotify)) {
    bleDisconnect();
    return bleReply("ERR Benachrichtigung abgelehnt");
  }
  bleChar = chr;
  bleReply("CONNECTED");
}

static void bleWrite(const String &hex) {
  uint8_t data[64];
  size_t len = hex.length() / 2;
  if (hex.length() % 2 || len == 0 || len > sizeof(data)) return bleReply("ERR Laenge");
  for (size_t i = 0; i < len; i++) {
    if (!isxdigit(hex[2 * i]) || !isxdigit(hex[2 * i + 1])) return bleReply("ERR Hex");
    const char pair[3] = {hex[2 * i], hex[2 * i + 1], 0};
    data[i] = strtoul(pair, nullptr, 16);
  }
  if (!bleChar || !bleClient->isConnected()) return bleReply("ERR nicht verbunden");
  if (!bleChar->writeValue(data, len, false)) bleReply("ERR Schreiben");
}

static String infoFields() {
  char s[200];
  snprintf(s, sizeof(s),
           "fw=%s uptime=%u heap=%u minheap=%u block=%u minblock=%u rssi=%d reset=%d restarts=%u why=%u",
           FW_VERSION, (unsigned)uptimeSeconds(), (unsigned)ESP.getFreeHeap(),
           (unsigned)ESP.getMinFreeHeap(), (unsigned)largestBlock(),
           (unsigned)min(minBlock, largestBlock()), (int)WiFi.RSSI(), (int)esp_reset_reason(),
           (unsigned)restartLog.count, (unsigned)lastWhy);
  return s;
}

static void bleHandleLine(String line) {
  line.trim();
  int sp = line.indexOf(' ');
  String cmd = sp < 0 ? line : line.substring(0, sp);
  String arg = sp < 0 ? "" : line.substring(sp + 1);
  if (cmd == "INFO") {
    bleReply("INFO " + infoFields());
  } else if (cmd == "SCAN") {
    bleScan(arg.toInt());
  } else if (cmd == "CONN") {
    int typeAt = arg.indexOf(' ');
    String mac = typeAt < 0 ? arg : arg.substring(0, typeAt);
    if (mac.length() != 17) return bleReply("ERR MAC");
    bleConnect(mac, typeAt < 0 ? 0 : arg.substring(typeAt + 1).toInt());
  } else if (cmd == "TX") {
    bleWrite(arg);
  } else if (cmd == "DISC") {
    bleDisconnect();
    bleReply("DISCONNECTED");
  } else if (cmd.length()) {
    bleReply("ERR unbekannter Befehl");
  }
}

// Eigener Task: Verbindungsaufbau blockiert mehrere Sekunden und darf RS485
// und Webseite nicht aufhalten.
static void bleTask(void *) {
  esp_task_wdt_add(nullptr);
  String line;
  line.reserve(200);
  for (;;) {
    esp_task_wdt_reset();
    if (bleServer.hasClient()) {
      WiFiClient incoming = bleServer.available();
      if (bleTcp && bleTcp.connected()) {
        incoming.stop();
      } else if (!clientAllowed(incoming, PORT_BLE)) {
        incoming.stop();
      } else {
        bleTcp.stop();
        bleTcp = incoming;
        bleTcpPeer = (uint32_t)bleTcp.remoteIP();
        bleTcp.setNoDelay(true);
        enableKeepalive(bleTcp);
        line = "";
      }
    }
    bleTcpConnected = bleTcp && bleTcp.connected();
    neeyConnected = bleChar != nullptr;
    if (!bleTcpConnected && bleClient && bleClient->isConnected()) bleDisconnect();

    if (bleTcpConnected && bleTcp.available()) {
      char c = bleTcp.read();
      if (c == '\n') {
        bleHandleLine(line);
        line = "";
      } else if (line.length() < 200) {
        line += c;
      }
      if (bleTcp.available()) continue;
    }
    bleForward();
    if (bleLost) {
      bleLost = false;
      if (bleChar) {
        bleChar = nullptr;
        bleReply("DISCONNECTED");
      }
    }
    vTaskDelay(pdMS_TO_TICKS(5));
  }
}

// ------------------------------------------------------------------------ WLAN

static bool apActive = false;
static uint32_t wifiLostSince = 0;
static uint32_t lastContact = 0;  // zuletzt Go-Programm oder Browser verbunden

static String chipSuffix() {
  char s[5];
  snprintf(s, sizeof(s), "%04X", (unsigned)((ESP.getEfuseMac() >> 32) & 0xFFFF));
  return s;
}

static void startAp() {
  if (apActive) return;
  apActive = true;
  WiFi.mode(cfg.ssid.length() ? WIFI_AP_STA : WIFI_AP);
  WiFi.softAP(("BMS-Gateway-" + chipSuffix()).c_str(), DEFAULT_PASSWORD);
}

static void wifiSetup() {
  WiFi.persistent(false);
  WiFi.setHostname(cfg.host.c_str());
  WiFi.setAutoReconnect(true);
  if (!cfg.ssid.length()) return startAp();
  WiFi.mode(WIFI_STA);
  WiFi.begin(cfg.ssid.c_str(), cfg.wifiPass.c_str());
  wifiLostSince = millis();
}

static void wifiLoop() {
  static uint32_t lastTry = 0;
  static bool mdns = false;
  static uint32_t connectedSince = 0;
  if (!cfg.ssid.length()) {
    if (millis() > TRIAL_OK_MS) trialPassed();
    return;
  }
  if (WiFi.status() == WL_CONNECTED) {
    wifiLostSince = 0;
    if (!connectedSince) connectedSince = millis() | 1;
    if (millis() - connectedSince > TRIAL_OK_MS) trialPassed();
    // Der Chip kann sich fuer verbunden halten, obwohl nichts mehr ankommt.
    // Meldet sich lange niemand, das WLAN deshalb neu aufbauen.
    if (bleTcpConnected || (rs485Client && rs485Client.connected())) lastContact = millis();
    if (millis() - lastContact > WIFI_REFRESH_MS) {
      lastContact = lastTry = millis();
      WiFi.reconnect();
    }
    if (!mdns) mdns = MDNS.begin(cfg.host.c_str());
    if (apActive && WiFi.softAPgetStationNum() == 0) {
      apActive = false;
      WiFi.softAPdisconnect(true);
      WiFi.mode(WIFI_STA);
    }
    return;
  }
  connectedSince = 0;
  if (!wifiLostSince) wifiLostSince = millis() | 1;
  uint32_t lost = millis() - wifiLostSince;
  if (lost > AP_FALLBACK_MS) startAp();
  if (WiFi.softAPgetStationNum() == 0) {
    if (onTrial && lost > TRIAL_FAIL_MS) restartNow(WHY_TRIAL);
    if (lost > WIFI_REBOOT_MS) restartNow(WHY_WIFI);
  }
  // Waehrend jemand am Einrichtungs-WLAN haengt nicht neu verbinden, das
  // wuerde den Funkkanal wechseln und ihn hinauswerfen.
  if (millis() - lastTry > 20000 && WiFi.softAPgetStationNum() == 0) {
    lastTry = millis();
    WiFi.begin(cfg.ssid.c_str(), cfg.wifiPass.c_str());
  }
}

// -------------------------------------------------------------------- Webseite

static WebServer web(80);
static Why restartPending = WHY_NONE;

static String esc(const String &s) {
  String out;
  for (unsigned int i = 0; i < s.length(); i++) {
    switch (s[i]) {
      case '&': out += "&amp;"; break;
      case '<': out += "&lt;"; break;
      case '>': out += "&gt;"; break;
      case '"': out += "&quot;"; break;
      case '\'': out += "&#39;"; break;
      default: out += s[i];
    }
  }
  return out;
}

static bool authorized() {
  if (web.authenticate("admin", cfg.devPass.c_str())) return true;
  web.requestAuthentication();
  return false;
}

static const char *PAGE_HEAD =
    "<!DOCTYPE html><html lang=de><meta charset=utf-8><meta name=viewport "
    "content='width=device-width'><title>BMS-Gateway</title><style>body{font:16px "
    "sans-serif;max-width:32em;margin:1em auto;padding:0 1em}label{display:block;margin:.6em 0}"
    "input{width:100%;box-sizing:border-box;padding:.4em}td{padding:.2em 1em .2em 0}</style>"
    "<h1>BMS-Gateway</h1>";

static void pageStatus() {
  lastContact = millis();
  String h;
  h.reserve(3072);  // einmal belegen statt bei jeder Zeile zu wachsen
  h = PAGE_HEAD;
  auto row = [&](const char *k, const String &v) {
    h += "<tr><td>" + String(k) + "<td>" + v;
  };
  h += "<table>";
  // Das Go-Programm haelt den Bluetooth-Kanal (Port 2486) immer offen, den
  // RS485-Kanal erst, wenn es BMS sucht oder abfragt.
  row("Go-Programm", bleTcpConnected ? "<b>verbunden</b>, " + IPAddress(bleTcpPeer).toString()
                                     : String("nicht verbunden"));
  row("BMS (RS485)", rs485Client && rs485Client.connected()
                         ? "wird genutzt von " + rs485Client.remoteIP().toString()
                         : String("keine Abfrage aktiv"));
  row("Neey (Bluetooth)", neeyConnected ? "Balancer wird gerade gelesen"
                                        : "gerade keiner verbunden");
  row("Firmware", String(FW_VERSION) + (onTrial ? " (auf Probe, gleich best&auml;tigt)" : ""));
  uint32_t up = uptimeSeconds() / 60;
  row("Laufzeit", String(up / 1440) + " Tage " + String(up / 60 % 24) + " h " + String(up % 60) + " min");
  row("Letzter Start", String(restartText()) + ", " + String(restartLog.count) +
                           " Neustarts seit Strom an");
  row("WLAN", WiFi.status() == WL_CONNECTED
                  ? esc(cfg.ssid) + ", " + WiFi.localIP().toString() + ", " + String(WiFi.RSSI()) + " dBm"
                  : String("nicht verbunden"));
  row("Freier Speicher", String(ESP.getFreeHeap() / 1024) + " kB (Minimum " +
                             String(ESP.getMinFreeHeap() / 1024) + " kB)");
  row("Gr&ouml;&szlig;ter freier Block", String(largestBlock() / 1024) + " kB (Minimum " +
                                             String(min(minBlock, largestBlock()) / 1024) + " kB)");
  row("RS485-Anschluss", "RX GPIO" + String(cfg.rxPin) + ", TX GPIO" + String(cfg.txPin) + ", " +
                   String(cfg.baud) + " Baud");
  row("RS485 Bytes", "gesendet " + String(rs485Tx) + ", empfangen " + String(rs485Rx));
  row("Datenports", cfg.key.length() ? "mit Schl&uuml;ssel gesch&uuml;tzt" : "offen f&uuml;r alle im Netz");
  h += "</table><p>Ein Balancer wird nur kurz zum Lesen verbunden. Die Seite aktualisiert sich "
       "alle 5 Sekunden.<p><a href=/setup>Einstellungen und Update</a>";
  web.sendHeader("Refresh", "5");
  web.send(200, "text/html", h);
}

static void pageSetup() {
  if (!authorized()) return;
  lastContact = millis();
  String h;
  h.reserve(4096);
  h = PAGE_HEAD;
  h += "<form method=post action=/save>";
  auto field = [&](const char *label, const char *name, const String &value, const char *extra) {
    h += "<label>" + String(label) + "<input name=" + name + " value=\"" + esc(value) + "\" " + extra + "></label>";
  };
  field("WLAN-Name", "ssid", cfg.ssid, "maxlength=32 required");
  field("WLAN-Passwort (leer = unver&auml;ndert)", "wpass", "", "type=password maxlength=63");
  field("Name im Netz", "host", cfg.host, "maxlength=31 pattern='[A-Za-z0-9\\-]+'");
  field("RS485 RX-Pin (GPIO)", "rx", String(cfg.rxPin), "type=number");
  field("RS485 TX-Pin (GPIO)", "tx", String(cfg.txPin), "type=number");
  field("RS485 Baud", "baud", String(cfg.baud), "type=number");
  field("Neues Passwort f&uuml;r diese Seite (leer = unver&auml;ndert)", "dpass", "",
        "type=password maxlength=40");
  field(cfg.key.length() ? "Schl&uuml;ssel f&uuml;r das Go-Programm (leer = unver&auml;ndert)"
                         : "Schl&uuml;ssel f&uuml;r das Go-Programm (leer = Datenports offen)",
        "key", "", "type=password autocomplete=new-password minlength=12 maxlength=64");
  if (cfg.key.length())
    h += "<label><input type=checkbox name=nokey value=1 style='width:auto'> Schl&uuml;ssel l&ouml;schen, Datenports &ouml;ffnen</label>";
  h += "<button>Speichern und neu starten</button></form><h2>Firmware-Update</h2>"
       "<form method=post action=/update enctype=multipart/form-data>"
       "<input type=file name=fw accept=.bin required><button>Hochladen</button></form>";
  web.send(200, "text/html", h);
}

static void finish(int code, const String &text) {
  web.send(code, "text/html", String(PAGE_HEAD) + "<p>" + text + "<p><a href=/>Zur&uuml;ck</a>");
}

static void actionSave() {
  if (!authorized()) return;
  int rx = web.arg("rx").toInt(), tx = web.arg("tx").toInt();
  long baud = web.arg("baud").toInt();
  if (!usablePin(rx, false) || !usablePin(tx, true) || rx == tx)
    return finish(400, "Diese Pins sind nicht nutzbar. Nichts gespeichert.");
  if (baud < 1200 || baud > 115200) return finish(400, "Baudrate ung&uuml;ltig. Nichts gespeichert.");
  if (!web.arg("ssid").length()) return finish(400, "WLAN-Name fehlt. Nichts gespeichert.");
  String key = web.arg("key"), devPass = web.arg("dpass").length() ? web.arg("dpass") : cfg.devPass;
  key.trim();
  if (key.length() && (key.length() < 12 || key.length() > 64))
    return finish(400, "Der Schl&uuml;ssel braucht 12 bis 64 Zeichen. Nichts gespeichert.");
  // Mit dem bekannten Standardpasswort koennte jeder den Schluessel aendern.
  if (key.length() && devPass == DEFAULT_PASSWORD)
    return finish(400, "Bitte zuerst oder gleichzeitig ein eigenes Passwort f&uuml;r diese Seite setzen. Nichts gespeichert.");
  if (web.hasArg("nokey")) cfg.key = "";
  else if (key.length()) cfg.key = key;
  if (web.arg("ssid") != cfg.ssid || web.arg("wpass").length()) cfg.wifiPass = web.arg("wpass");
  cfg.ssid = web.arg("ssid");
  if (web.arg("host").length()) cfg.host = web.arg("host");
  if (web.arg("dpass").length()) cfg.devPass = web.arg("dpass");
  cfg.rxPin = rx;
  cfg.txPin = tx;
  cfg.baud = baud;
  if (!saveSettings())
    return finish(500, "Die Einstellungen lie&szlig;en sich nicht sicher speichern. Bitte noch einmal versuchen.");
  trialPassed();  // sonst braechte der Neustart die alte Firmware zurueck
  finish(200, "Gespeichert. Das Gateway startet neu.");
  restartPending = WHY_SETTINGS;
}

static bool updateAllowed = false;

static void updateUpload() {
  HTTPUpload &up = web.upload();
  esp_task_wdt_reset();
  if (up.status == UPLOAD_FILE_START) {
    updateAllowed = web.authenticate("admin", cfg.devPass.c_str());
    if (updateAllowed) {
      trialPassed();
      Update.begin(UPDATE_SIZE_UNKNOWN);
    }
  } else if (!updateAllowed) {
    return;
  } else if (up.status == UPLOAD_FILE_WRITE) {
    Update.write(up.buf, up.currentSize);
  } else if (up.status == UPLOAD_FILE_END) {
    Update.end(true);
  } else if (up.status == UPLOAD_FILE_ABORTED) {
    Update.abort();
    updateAllowed = false;
  }
}

static void actionUpdate() {
  if (!authorized()) return;
  bool ok = updateAllowed && Update.isFinished() && !Update.hasError();
  updateAllowed = false;
  if (!ok) return finish(500, "Update fehlgeschlagen, die alte Firmware bleibt aktiv.");
  finish(200, "Update eingespielt. Das Gateway startet neu.");
  restartPending = WHY_UPDATE;
}

// Taster (GPIO0) 6 Sekunden halten: Einstellungen loeschen.
static void buttonLoop() {
  static uint32_t pressed = 0;
  if (digitalRead(BUTTON_PIN) == HIGH) {
    pressed = 0;
  } else if (!pressed) {
    pressed = millis() | 1;
  } else if (millis() - pressed > 6000) {
    if (prefs.begin("gateway", false)) {
      prefs.clear();
      prefs.end();
    }
    trialPassed();
    restartNow(WHY_BUTTON);
  }
}

// ----------------------------------------------------------------------- Start

void setup() {
  Serial.begin(115200);
  restartInit();
  trialInit();
  loadSettings();
  pinMode(BUTTON_PIN, INPUT_PULLUP);
  Serial.printf("\nBMS-Gateway %s, Reset-Grund %d\n", FW_VERSION, (int)esp_reset_reason());

  // Haengt ein Task laenger als WDT_SECONDS, startet der Chip von selbst neu.
  esp_task_wdt_init(WDT_SECONDS, true);
  esp_task_wdt_add(nullptr);

  rs485.setRxBufferSize(2048);
  rs485.begin(cfg.baud, SERIAL_8N1, cfg.rxPin, cfg.txPin);

  wifiSetup();
  rs485Server.begin();
  bleServer.begin();

  NimBLEDevice::init("");
  bleQueue = xQueueCreate(24, sizeof(BleChunk));
  xTaskCreatePinnedToCore(bleTask, "ble", 8192, nullptr, 1, nullptr, 1);

  web.on("/", HTTP_GET, pageStatus);
  web.on("/setup", HTTP_GET, pageSetup);
  web.on("/save", HTTP_POST, actionSave);
  web.on("/update", HTTP_POST, actionUpdate, updateUpload);
  web.begin();
}

void loop() {
  static uint32_t lastReport = 0;
  esp_task_wdt_reset();
  wifiLoop();
  rs485Loop();
  web.handleClient();
  buttonLoop();
  heapLoop();
  if (restartPending != WHY_NONE) {
    delay(1000);
    restartNow(restartPending);
  }
  if (millis() - lastReport > 10000) {
    lastReport = millis();
    Serial.printf("IP %s  %s\n",
                  (apActive ? WiFi.softAPIP() : WiFi.localIP()).toString().c_str(),
                  infoFields().c_str());
  }
  delay(1);
}
