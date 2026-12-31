// BMS-Gateway: reiner Uebersetzer zwischen RS485/Bluetooth und WLAN.
//
// Copyright (C) 2026 SvenPausH. GNU General Public License v3 mit Zusatzerlaubnis
// fuer die Funk-Bibliotheken von Espressif, siehe LICENSE-EXCEPTION.txt.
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
//
// Fest verbunden: Das Go-Programm handelt ueber /pair einen Schluessel aus.
// Danach sperrt die Webseite Einstellungen und Update, beides geht nur noch
// verschluesselt ueber /manage und /firmware (siehe "Verwaltung"). Loesen kann
// das Go-Programm oder wer am Geraet steht (siehe "Loesen am Geraet").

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
#include <mbedtls/sha256.h>

#include "pairing.h"

#define FW_VERSION "0.3.2"
// Daran erkennt das Go-Programm eine passende Datei und ihre Version.
static const char FW_MARKER[] = "BMS-GATEWAY-FIRMWARE=" FW_VERSION;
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
static const uint32_t BUTTON_RELEASE_MS = 10UL * 1000;
static const uint32_t BUTTON_ERASE_MS = 25UL * 1000;
static const uint8_t POWER_CYCLES = 5;
static const uint32_t POWER_COUNT_MS = 1000;   // so lange muss der Strom mindestens an sein
static const uint32_t POWER_STABLE_MS = 10UL * 1000;  // danach gilt der Start als normal
static const uint32_t HELLO_MS = 30UL * 1000;
static const int ROAM_WEAK_DBM = -72;                 // erst darunter lohnt sich die Suche
static const int ROAM_BETTER_DB = 10;                 // so viel staerker muss der andere sein
static const uint32_t ROAM_WEAK_MS = 2UL * 60 * 1000;  // so lange schwach
static const uint32_t ROAM_PAUSE_MS = 15UL * 60 * 1000;  // zwischen zwei Suchen
static const uint32_t WIFI_TRY_MS = 60UL * 1000;
static const uint32_t WIFI_CONTACT_MS = 2UL * 60 * 1000;

SET_LOOP_TASK_STACK_SIZE(12 * 1024);  // der Schluesselaustausch braucht mehr als ueblich

// ------------------------------------------------------------------ Neustarts

// Steht im RTC-Speicher: uebersteht Neustarts, aber keinen Stromausfall. So
// muss dafuer nichts in den Flash geschrieben werden.
enum Why : uint32_t { WHY_NONE, WHY_SETTINGS, WHY_UPDATE, WHY_WIFI, WHY_HEAP, WHY_BLE, WHY_TRIAL, WHY_BUTTON, WHY_PAIRED, WHY_UNPAIRED, WHY_RELEASED };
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
    case WHY_TRIAL: return "neue Firmware ohne Verbindung, zur&uuml;ck zur alten";
    case WHY_BUTTON: return "Einstellungen per Taster gel&ouml;scht";
    case WHY_PAIRED: return "mit dem Go-Programm verbunden";
    case WHY_UNPAIRED: return "Verbindung im Go-Programm gel&ouml;st";
    case WHY_RELEASED: return "Verbindung am Ger&auml;t gel&ouml;st";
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

// Ohne gespeicherte Pins bleibt der RS485-Anschluss aus. Jede feste Vorgabe kann
// auf einer fremden Platine etwas schalten, zum Beispiel haengt an der
// ESP32_Relay X1 das Relais an GPIO16.
static const uint8_t NO_PIN = 255;

struct Settings {
  String ssid, wifiPass, host, devPass, key;
  uint8_t rxPin, txPin;  // beide NO_PIN: noch nicht eingestellt
  uint32_t baud;
  bool paired;           // key stammt vom Go-Programm, die Webseite ist gesperrt
  uint32_t peer;         // IP des Go-Programms
  uint16_t peerPort[2];  // seine Weboberflaeche: Port aus dem Browser, eigener Port
  bool hasPins() const { return rxPin != NO_PIN && txPin != NO_PIN; }
} cfg;
// key und paired aendern sich nur mit einem Neustart, weil auch der
// Bluetooth-Task sie liest.

static Preferences prefs;

static void loadSettings() {
  // Nur lesend: im Betrieb wird nichts in den Flash geschrieben.
  prefs.begin("gateway", true);
  cfg.ssid = prefs.getString("ssid", "");
  cfg.wifiPass = prefs.getString("wpass", "");
  cfg.host = prefs.getString("host", "bms-gateway");
  cfg.devPass = prefs.getString("dpass", DEFAULT_PASSWORD);
  cfg.key = prefs.getString("key", "");
  // Firmware bis 0.3.0 hat bei jedem Speichern auch die Pins abgelegt, sie gelten
  // also weiter, auch die fruehere Vorgabe 16/17.
  cfg.rxPin = prefs.getUChar("rx", NO_PIN);
  cfg.txPin = prefs.getUChar("tx", NO_PIN);
  if (!cfg.hasPins()) cfg.rxPin = cfg.txPin = NO_PIN;
  cfg.baud = prefs.getUInt("baud", 9600);
  cfg.paired = prefs.getBool("paired", false) && cfg.key.length();
  cfg.peer = prefs.getUInt("peer", 0);
  cfg.peerPort[0] = prefs.getUShort("port1", 0);
  cfg.peerPort[1] = prefs.getUShort("port2", 0);
  prefs.end();
}

// Schreibt die Einstellungen und liest sie zur Kontrolle zurueck.
static bool saveSettings(const Settings &cfg) {
  if (!prefs.begin("gateway", false)) return false;
  prefs.putString("ssid", cfg.ssid);
  prefs.putString("wpass", cfg.wifiPass);
  prefs.putString("host", cfg.host);
  prefs.putString("dpass", cfg.devPass);
  prefs.putString("key", cfg.key);
  if (cfg.hasPins()) {
    prefs.putUChar("rx", cfg.rxPin);
    prefs.putUChar("tx", cfg.txPin);
  } else {
    if (prefs.isKey("rx")) prefs.remove("rx");
    if (prefs.isKey("tx")) prefs.remove("tx");
  }
  prefs.putUInt("baud", cfg.baud);
  prefs.putBool("paired", cfg.paired);
  prefs.putUInt("peer", cfg.peer);
  prefs.putUShort("port1", cfg.peerPort[0]);
  prefs.putUShort("port2", cfg.peerPort[1]);
  bool ok = prefs.getString("ssid", "") == cfg.ssid && prefs.getString("wpass", "") == cfg.wifiPass &&
            prefs.getString("host", "") == cfg.host && prefs.getString("dpass", "") == cfg.devPass &&
            prefs.getString("key", "") == cfg.key && prefs.getUChar("rx", NO_PIN) == cfg.rxPin &&
            prefs.getUChar("tx", NO_PIN) == cfg.txPin && prefs.getUInt("baud", 0) == cfg.baud &&
            prefs.getBool("paired", !cfg.paired) == cfg.paired;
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

// Zeitpunkt des letzten Kontakts, bei dem sich jemand mit dem Schluessel
// ausgewiesen hat. 0 = seit dem Start noch keiner.
static volatile uint32_t lastTrusted = 0;
static void trusted() { lastTrusted = millis() | 1; }

static int randomBytes(void *, unsigned char *out, size_t len) {
  esp_fill_random(out, len);
  return 0;
}

static std::string randomHex(size_t len) {
  std::string raw(len, '\0');
  esp_fill_random(&raw[0], len);
  return pairing::toHex(raw);
}

// Prueft einen neuen Client. Der Schluessel selbst geht nie durchs Netz.
static bool clientAllowed(WiFiClient &client, uint16_t port) {
  if (!cfg.key.length()) return true;
  std::string nonce = randomHex(16), line;
  client.print(("AUTH " + nonce + "\n").c_str());
  for (uint32_t start = millis(); millis() - start < 1500 && line.size() < 80;) {
    if (!client.available()) {
      if (!client.connected()) return false;
      delay(2);
      continue;
    }
    char c = client.read();
    if (c == '\n') break;
    line += c;
  }
  std::string mac = pairing::hmac(cfg.key.c_str(), nonce + ":" + std::to_string(port));
  bool ok = !mac.empty() && pairing::same(line, "AUTH " + pairing::toHex(mac));
  client.print(ok ? "OK\n" : "DENIED\n");
  if (ok) trusted();
  return ok;
}

// ----------------------------------------------------------------------- RS485

static HardwareSerial &rs485 = Serial2;
static WiFiServer rs485Server(PORT_RS485, 2);
static WiFiClient rs485Client;
static uint64_t rs485Tx = 0, rs485Rx = 0;

// Empfangenes sammelt sich hier kurz. Einzeln verschickt waere eine Antwort bei
// 9600 Baud auf rund 20 Funkpakete verteilt, und schon ein verlorenes haelt den
// Rest ueber eine Sekunde lang auf. Laenger als RS485_HOLD_MS darf nichts liegen
// bleiben: Das Go-Programm haelt 40 ms Ruhe fuer eine Sendepause am Bus.
static const uint32_t RS485_HOLD_MS = 25;
static uint8_t rs485Buf[256];
static size_t rs485Have = 0;
static uint32_t rs485First = 0, rs485Last = 0;

static void rs485Forward() {
  int n = cfg.hasPins() ? rs485.available() : 0;
  if (n > 0) {
    n = rs485.readBytes(rs485Buf + rs485Have, min(n, (int)(sizeof(rs485Buf) - rs485Have)));
    rs485Rx += n;
    rs485Last = millis();
    if (!rs485Have) rs485First = rs485Last;
    rs485Have += n;
  }
  if (!rs485Have) return;
  // Zwei Zeichen lang nichts Neues: Die Nachricht ist wohl zu Ende.
  const uint32_t quiet = 2 + 20000 / cfg.baud, now = millis();
  if (rs485Have < sizeof(rs485Buf) && now - rs485Last < quiet && now - rs485First < RS485_HOLD_MS) return;
  if (rs485Client && rs485Client.connected()) rs485Client.write(rs485Buf, rs485Have);
  rs485Have = 0;
}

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
      rs485Have = 0;
    }
  }

  uint8_t buf[256];
  if (rs485Client && rs485Client.connected()) {
    int n = rs485Client.available();
    if (n > 0) {
      n = rs485Client.read(buf, min(n, (int)sizeof(buf)));
      if (n > 0 && cfg.hasPins()) {
        rs485.write(buf, n);
        rs485Tx += n;
      }
    }
  }
  rs485Forward();
}

// ------------------------------------------------------------------- Bluetooth
//
// Befehle vom Go-Programm (je eine Zeile):
//   INFO                  Antwort: INFO fw=.. uptime=.. heap=.. block=.. rssi=.. usw.
//   SCAN <sekunden>       Antwort: DEV <mac> <adresstyp> <rssi> <name> ..., SCANEND
//   CONN <mac> <typ>      waehlt ein Geraet aus, Antwort: CONNECTED oder ERR <text>
//   TX <hex>              schreibt auf Characteristic FFE1; bei Fehler ERR <text>
//   DISC                  beendet die Auswahl, Antwort: DISCONNECTED
//   HOLD <mac>/<typ> ...  diese Geraete dauerhaft verbinden, Antwort: HOLDING <anzahl>
//   FREE <sekunden>       alle so lange loslassen, 0 = wieder verbinden, Antwort: OK
// Unaufgefordert: RX <hex> (Benachrichtigung), DISCONNECTED (Verbindung weg)
//
// Gehalten wird unabhaengig vom Go-Programm: Die HOLD-Liste steht im Flash.
// CONN und DISC bauen bei einem gehaltenen Geraet nichts auf oder ab. Alle
// anderen Geraete werden wie frueher nur fuer die Dauer der Auswahl verbunden.
// Verschwindet das Go-Programm mitten in einer Auswahl oder gibt es sie nach
// einer Zeitueberschreitung auf, wird auch ein gehaltenes Geraet neu verbunden.

struct BleChunk {
  uint16_t len;
  uint8_t data[250];
};

struct BleLink {
  enum State : uint8_t { IDLE, CONNECTING, READY, CLOSING };
  NimBLEClient *client = nullptr;
  NimBLERemoteCharacteristic *chr = nullptr;
  NimBLEAddress addr;
  volatile State state = IDLE;
  bool held = false;       // dauerhaft verbinden
  uint8_t fails = 0;       // vergebliche Versuche hintereinander
  uint32_t since = 0;      // Beginn von CONNECTING oder CLOSING
  uint32_t retryAt = 0;    // vorher kein neuer Versuch
  // Setzt der Bluetooth-Stack, ausgewertet wird im Bluetooth-Task.
  volatile bool up = false, failed = false, ended = false;
  volatile int reason = 0;
  // Abrisse dieser Dauerverbindung und der letzte Grund (Code von NimBLE).
  volatile uint16_t lost = 0;
  volatile int lostReason = 0;
};

// Anzahl der Verbindungen aus platformio.ini. Laut Espressif laufen drei
// stabil, technisch gehen neun.
static const uint8_t LINKS = NIMBLE_MAX_CONNECTIONS;
static const uint32_t LINK_MIN_BLOCK = 24 * 1024;  // darunter keine weitere Dauerverbindung
static const uint32_t LINK_RETRY_MS = 30UL * 1000;
static const uint32_t FREE_MAX_S = 30 * 60;

static WiFiServer bleServer(PORT_BLE, 2);
static WiFiClient bleTcp;
static QueueHandle_t bleQueue;
static BleLink links[LINKS];
static NimBLEAddress holdList[LINKS];
static volatile uint8_t holdCount = 0;
static BleLink *selected = nullptr;   // damit redet das Go-Programm gerade
static BleLink *discReply = nullptr;  // DISCONNECTED melden, sobald getrennt
static bool wantedOpen = false;       // CONN wartet auf eine Verbindung
static NimBLEAddress wanted;
static int scanWanted = 0;
static uint8_t bleStuck = 0;
static NimBLERemoteCharacteristic *volatile notifyFrom = nullptr;
static volatile uint32_t freeUntil = 0;  // 0 = nicht freigegeben
static volatile bool bleTcpConnected = false;
static volatile uint32_t bleTcpPeer = 0;  // IP des Go-Programms, fuer die Statusseite
static volatile bool bleBusy = false;     // gerade kein guter Moment fuer eine WLAN-Suche
static volatile bool neeySelected = false;
static volatile bool wifiScanning = false;
static volatile bool flashBusy = false;   // Firmware wird empfangen
static volatile uint32_t bleDropped = 0;
static volatile uint32_t linkDrops = 0;   // ungewollt verlorene Dauerverbindungen

static bool due(uint32_t at) { return (int32_t)(millis() - at) >= 0; }

static uint32_t freeLeft() {
  uint32_t until = freeUntil;
  return until && !due(until) ? (until - millis() + 999) / 1000 : 0;
}

class LinkEvents : public NimBLEClientCallbacks {
 public:
  BleLink *link = nullptr;
  void onConnect(NimBLEClient *) override { link->up = true; }
  void onConnectFail(NimBLEClient *, int reason) override {
    link->reason = reason;
    link->failed = true;
  }
  void onDisconnect(NimBLEClient *, int reason) override {
    link->reason = reason;
    link->ended = true;
  }
};
static LinkEvents linkEvents[LINKS];

static void onNotify(NimBLERemoteCharacteristic *chr, uint8_t *data, size_t len, bool) {
  if (chr != notifyFrom) return;  // nur das ausgewaehlte Geraet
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
  // Laeuft staendig, deshalb fester Puffer statt String. Was zusammen ankommt,
  // geht auch zusammen weiter, das spart Funkpakete.
  static const size_t LINE = 3 + 2 * sizeof(chunk.data) + 1;
  static char line[2 * LINE];
  size_t n = 0;
  auto flush = [&]() {
    if (n && bleTcp && bleTcp.connected()) bleTcp.write((const uint8_t *)line, n);
    n = 0;
  };
  while (xQueueReceive(bleQueue, &chunk, 0) == pdTRUE) {
    if (n + LINE > sizeof(line)) flush();
    line[n++] = 'R';
    line[n++] = 'X';
    line[n++] = ' ';
    for (uint16_t i = 0; i < chunk.len; i++) {
      line[n++] = digits[chunk.data[i] >> 4];
      line[n++] = digits[chunk.data[i] & 15];
    }
    line[n++] = '\n';
  }
  flush();
}

static BleLink *linkOf(const NimBLEAddress &addr) {
  for (BleLink &l : links)
    if (l.addr == addr) return &l;
  return nullptr;
}

static BleLink *freeLink() {
  for (BleLink &l : links)
    if (l.state == BleLink::IDLE && !l.held && !(wantedOpen && l.addr == wanted)) return &l;
  return nullptr;
}

static bool isWanted(const BleLink &l) { return wantedOpen && l.addr == wanted; }

static bool inHoldList(const NimBLEAddress &addr) {
  for (uint8_t i = 0; i < holdCount; i++)
    if (holdList[i] == addr) return true;
  return false;
}

static void linkState(BleLink &l, BleLink::State state) {
  l.state = state;
  l.since = millis();
}

// Die Funkverbindung ist beendet, der Platz wieder benutzbar.
static void linkIdle(BleLink &l) {
  linkState(l, BleLink::IDLE);
  l.chr = nullptr;
  l.up = l.failed = l.ended = false;
  l.retryAt = millis() + 500;
  if (discReply == &l) {
    discReply = nullptr;
    bleReply("DISCONNECTED");
  }
}

// Trennt oder bricht den Aufbau ab. Fertig ist das erst mit linkIdle.
static void linkClose(BleLink &l) {
  if (l.state != BleLink::CONNECTING && l.state != BleLink::READY) return;
  bool ready = l.state == BleLink::READY;
  l.chr = nullptr;
  linkState(l, BleLink::CLOSING);
  if (ready || l.up) {
    l.up = false;
    l.client->disconnect();
  } else {
    l.client->cancelConnect();
  }
}

static void linkFailed(BleLink &l, const String &text) {
  if (isWanted(l)) {
    wantedOpen = false;
    bleReply("ERR " + text);
  }
  if (l.fails < 5) l.fails++;
  l.retryAt = millis() + min(LINK_RETRY_MS, (uint32_t)1000 << l.fails);
}

// Mehrmals kein Ende eines Vorgangs: Der Funkteil haengt.
static void linkStuck() {
  if (++bleStuck >= 3) restartNow(WHY_BLE);
}

static void linkSelect(BleLink &l) {
  wantedOpen = false;
  xQueueReset(bleQueue);
  selected = &l;
  notifyFrom = l.chr;
  bleReply("CONNECTED");
}

// Beendet die Auswahl. Mit cut wird auch eine Dauerverbindung getrennt.
static BleLink *linkDeselect(bool cut) {
  BleLink *l = selected;
  notifyFrom = nullptr;
  selected = nullptr;
  if (!l || (l->held && !cut)) return nullptr;
  linkClose(*l);
  return l;
}

static void linkConnect(BleLink &l) {
  if (!l.client) {
    LinkEvents &events = linkEvents[&l - links];
    l.client = NimBLEDevice::createClient();
    if (!l.client) return linkFailed(l, "kein Bluetooth-Client");
    events.link = &l;
    l.client->setClientCallbacks(&events, false);
    l.client->setConnectTimeout(8000);
    // Alle 150 bis 200 ms ein Austausch laesst dem WLAN und den anderen
    // Verbindungen Luft, sie teilen sich eine Antenne. Erst 10 Sekunden Stille
    // gelten als Abriss, damit eine kurze Stoerung keine Verbindung kostet.
    l.client->setConnectionParams(120, 160, 0, 1000);
  }
  l.up = l.failed = l.ended = false;
  linkState(l, BleLink::CONNECTING);
  if (l.client->connect(l.addr, true, true)) return;
  int code = l.client->getLastError();
  linkIdle(l);
  linkFailed(l, "nicht erreichbar, Code " + String(code));
  if (code == BLE_HS_EREJECT || code == BLE_HS_EALREADY) linkStuck();
}

static void linkSetup(BleLink &l) {
  NimBLERemoteService *service = l.client->getService("FFE0");
  NimBLERemoteCharacteristic *chr = service ? service->getCharacteristic("FFE1") : nullptr;
  const char *error = nullptr;
  if (!chr || !chr->canNotify()) error = "kein Neey (Dienst FFE0/FFE1 fehlt)";
  else if (!chr->subscribe(true, onNotify)) error = "Benachrichtigung abgelehnt";
  if (error) {
    linkFailed(l, error);
    return linkClose(l);
  }
  l.chr = chr;
  linkState(l, BleLink::READY);
  l.fails = bleStuck = 0;
  if (isWanted(l)) linkSelect(l);
}

static void linkLoop(BleLink &l) {
  uint32_t took = millis() - l.since;
  switch (l.state) {
    case BleLink::IDLE:
      break;
    case BleLink::CONNECTING:
      if (l.failed || l.ended) {
        int code = l.reason;
        linkIdle(l);
        linkFailed(l, "nicht erreichbar, Code " + String(code));
      } else if (l.up) {
        linkSetup(l);
      } else if (took > 20000) {
        linkFailed(l, "nicht erreichbar, keine Antwort vom Funkteil");
        linkClose(l);
      }
      break;
    case BleLink::READY:
      if (!l.ended) break;
      if (l.held) {
        linkDrops++;
        l.lostReason = l.reason;
        l.lost++;
      }
      if (selected == &l) {
        linkDeselect(false);
        bleReply("DISCONNECTED");
      }
      linkIdle(l);
      break;
    case BleLink::CLOSING:
      if (l.ended || l.failed) {
        linkIdle(l);
      } else if (l.up) {  // kam doch noch zustande
        l.up = false;
        l.client->disconnect();
      } else if (took > 10000) {
        linkIdle(l);
        linkStuck();
      }
      break;
  }
}

static void linksLoop() {
  if (freeUntil && due(freeUntil)) {
    freeUntil = 0;
    for (BleLink &l : links) l.fails = 0;
  }
  bool moving = false;
  for (BleLink &l : links) {
    linkLoop(l);
    // Nach jeder Aenderung der Liste loslassen, was nicht mehr dazugehoert.
    l.held = !freeUntil && inHoldList(l.addr);
    if (!l.held && selected != &l && !isWanted(l)) linkClose(l);
    if (scanWanted && l.state == BleLink::CONNECTING && !isWanted(l)) linkClose(l);
    moving |= l.state == BleLink::CONNECTING || l.state == BleLink::CLOSING;
  }
  for (uint8_t i = 0; !freeUntil && i < holdCount; i++) {
    if (linkOf(holdList[i])) continue;
    BleLink *l = freeLink();
    if (!l) break;
    l->addr = holdList[i];
    l->lost = 0;
    l->lostReason = 0;
    l->held = true;
    l->fails = 0;
    l->retryAt = millis();
  }
  if (wantedOpen) {
    BleLink *l = linkOf(wanted);
    if (!l && (l = freeLink())) {
      l->addr = wanted;
      l->fails = 0;
      l->retryAt = millis();
    }
    if (!l && !moving) {
      wantedOpen = false;
      bleReply("ERR alle Bluetooth-Verbindungen sind belegt");
    } else if (l && l->state == BleLink::READY) {
      linkSelect(*l);
    }
  }
  bleBusy = moving || wantedOpen || scanWanted || selected;
  neeySelected = selected != nullptr;
  // Der Funkteil baut immer nur eine Verbindung gleichzeitig auf.
  if (moving || scanWanted || wifiScanning || flashBusy) return;
  BleLink *next = nullptr;
  for (BleLink &l : links) {
    if (l.state != BleLink::IDLE || !due(l.retryAt)) continue;
    if (isWanted(l)) {
      next = &l;
      break;
    }
    // Ein Versuch dauert bis zu 8 Sekunden. Wer zuletzt erreichbar war, kommt
    // deshalb vor denen, die schon laenger fehlen.
    if (l.held && (!next || l.fails < next->fails ||
                   (l.fails == next->fails && (int32_t)(l.retryAt - next->retryAt) < 0)))
      next = &l;
  }
  // Lieber ein Neey weniger als ein Gateway ohne Speicher.
  if (!next || (!isWanted(*next) && largestBlock() < LINK_MIN_BLOCK)) return;
  bleBusy = true;
  linkConnect(*next);
}

static void bleScan(int seconds) {
  NimBLEScan *scan = NimBLEDevice::getScan();
  scan->setActiveScan(true);
  scan->setInterval(100);
  scan->setWindow(50);  // halbe Zeit bleibt frei fuers WLAN
  scan->setMaxResults(60);
  NimBLEScanResults results = scan->getResults(constrain(seconds, 1, 15) * 1000, false);
  auto report = [](const NimBLEAddress &addr, int rssi, const String &name) {
    bleReply("DEV " + String(addr.toString().c_str()) + " " + String(addr.getType()) + " " + String(rssi) + " " + name);
  };
  for (int i = 0; i < results.getCount(); i++) {
    const NimBLEAdvertisedDevice *dev = results.getDevice(i);
    String name = dev->getName().c_str();
    for (unsigned int c = 0; c < name.length(); c++)
      if ((uint8_t)name[c] < 32) name[c] = ' ';
    report(dev->getAddress(), dev->getRSSI(), name);
  }
  scan->clearResults();
  // Verbundene Geraete melden sich bei einer Suche nicht.
  for (BleLink &l : links)
    if (l.state == BleLink::READY && !l.ended) report(l.addr, l.client->getRssi(), "Neey (verbunden)");
  bleReply("SCANEND");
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
  if (!selected || selected->ended) return bleReply("ERR nicht verbunden");
  if (!selected->chr->writeValue(data, len, false)) bleReply("ERR Schreiben");
}

static String holdText() {
  String out;
  for (uint8_t i = 0; i < holdCount; i++) {
    if (i) out += ' ';
    out += holdList[i].toString().c_str();
    out += '/';
    out += String(holdList[i].getType());
  }
  return out;
}

// Uebernimmt "<mac>/<typ> <mac>/<typ> ...". Bei einem Fehler bleibt die alte Liste.
static bool holdParse(const String &text) {
  NimBLEAddress list[LINKS];
  uint8_t count = 0;
  for (int at = 0; at < (int)text.length();) {
    int end = text.indexOf(' ', at);
    if (end < 0) end = text.length();
    String item = text.substring(at, end);
    at = end + 1;
    if (!item.length()) continue;
    if (count == LINKS || item.length() != 19 || item[17] != '/' || item[18] < '0' || item[18] > '3') return false;
    NimBLEAddress addr(std::string(item.substring(0, 17).c_str()), item[18] - '0');
    if (addr.isNull()) return false;
    for (uint8_t i = 0; i < count; i++)
      if (list[i] == addr) return false;
    list[count++] = addr;
  }
  holdCount = 0;
  for (uint8_t i = 0; i < count; i++) holdList[i] = list[i];
  holdCount = count;
  return true;
}

static void holdLoad() {
  Preferences p;
  if (!p.begin("gateway", true)) return;
  holdParse(p.getString("hold", ""));
  p.end();
}

static void holdSave() {
  Preferences p;
  if (!p.begin("gateway", false)) return;
  p.putString("hold", holdText());
  p.end();
}

// Geloest vom Go-Programm gehoeren die Balancer niemandem mehr.
static void holdForget() {
  Preferences p;
  if (!p.begin("gateway", false)) return;
  p.remove("hold");
  p.end();
}

static uint8_t heldReady() {
  uint8_t n = 0;
  for (const BleLink &l : links) n += l.held && l.state == BleLink::READY;
  return n;
}

// Feste Texte, damit auch der Bluetooth-Task sie gefahrlos lesen kann.
static const char *volatile wifiResult = "-";   // letzter Wechsel: try, ok, nowifi, nocontact, nosave
static const char *volatile helloResult = "-";  // letzte eigene Meldung beim Go-Programm: ok, failed

static String infoFields() {
  // links: je Geraet der HOLD-Liste eine Ziffer, 1 = verbunden.
  char states[LINKS + 1] = "-";
  for (uint8_t i = 0; i < holdCount; i++) {
    const BleLink *l = linkOf(holdList[i]);
    states[i] = l && l->state == BleLink::READY ? '1' : '0';
    states[i + 1] = 0;
  }
  // lost: je Geraet der HOLD-Liste <abrisse>:<letzter grund>.
  char lost[LINKS * 13 + 2] = "-";
  for (uint8_t i = 0, at = 0; i < holdCount; i++) {
    const BleLink *l = linkOf(holdList[i]);
    at += snprintf(lost + at, sizeof(lost) - at, "%s%u:%d", i ? "," : "", l ? (unsigned)l->lost : 0,
                   l ? (int)l->lostReason : 0);
    if (at >= sizeof(lost)) break;
  }
  char s[440];
  snprintf(s, sizeof(s),
           "fw=%s uptime=%u heap=%u minheap=%u block=%u minblock=%u rssi=%d reset=%d restarts=%u why=%u "
           "paired=%d trial=%d wifi=%s hello=%s maxlinks=%u links=%s free=%u drops=%u rs485=%d lost=%s",
           FW_VERSION, (unsigned)uptimeSeconds(), (unsigned)ESP.getFreeHeap(),
           (unsigned)ESP.getMinFreeHeap(), (unsigned)largestBlock(),
           (unsigned)min(minBlock, largestBlock()), (int)WiFi.RSSI(), (int)esp_reset_reason(),
           (unsigned)restartLog.count, (unsigned)lastWhy, (int)cfg.paired, (int)onTrial, wifiResult,
           helloResult, (unsigned)LINKS, states, (unsigned)freeLeft(), (unsigned)linkDrops, (int)cfg.hasPins(), lost);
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
    scanWanted = max(1, (int)arg.toInt());
  } else if (cmd == "CONN") {
    int typeAt = arg.indexOf(' ');
    String mac = typeAt < 0 ? arg : arg.substring(0, typeAt);
    if (mac.length() != 17) return bleReply("ERR MAC");
    NimBLEAddress addr(std::string(mac.c_str()), typeAt < 0 ? 0 : arg.substring(typeAt + 1).toInt());
    if (addr.isNull()) return bleReply("ERR MAC");
    if (freeUntil) return bleReply("ERR Bluetooth ist gerade freigegeben");
    if (!selected || !(selected->addr == addr)) linkDeselect(false);
    selected = nullptr;
    wanted = addr;
    wantedOpen = true;
    // Nicht erst die Pause nach einem Fehlversuch abwarten.
    BleLink *l = linkOf(addr);
    if (l && l->state == BleLink::IDLE) l->retryAt = millis();
  } else if (cmd == "TX") {
    bleWrite(arg);
  } else if (cmd == "DISC") {
    wantedOpen = false;
    discReply = linkDeselect(false);
    if (!discReply) bleReply("DISCONNECTED");
  } else if (cmd == "HOLD") {
    String before = holdText();
    if (!holdParse(arg)) return bleReply("ERR Liste");
    if (holdText() != before) holdSave();
    bleReply("HOLDING " + String(holdCount));
  } else if (cmd == "FREE") {
    uint32_t seconds = constrain(arg.toInt(), 0L, (long)FREE_MAX_S);
    wantedOpen = false;
    linkDeselect(true);
    freeUntil = seconds ? (millis() + seconds * 1000) | 1 : 0;
    for (BleLink &l : links) {
      l.fails = 0;
      if (l.state == BleLink::IDLE) l.retryAt = millis();
    }
    bleReply("OK");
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
    if (!bleTcpConnected) {
      wantedOpen = false;
      scanWanted = 0;
      discReply = nullptr;
      // Mitten im Austausch abgebrochen: Diese Verbindung lieber neu aufbauen.
      if (selected) linkDeselect(true);
    }

    if (bleTcpConnected && bleTcp.available()) {
      char c = bleTcp.read();
      if (c == '\n') {
        if (cfg.key.length()) trusted();
        bleHandleLine(line);
        line = "";
      } else if (line.length() < 200) {
        line += c;
      }
      if (bleTcp.available()) continue;
    }
    bleForward();
    linksLoop();
    if (scanWanted) {
      bool moving = false;
      for (const BleLink &l : links) moving |= l.state == BleLink::CONNECTING || l.state == BleLink::CLOSING;
      if (!moving) {
        bleScan(scanWanted);
        scanWanted = 0;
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
  // Vorgabe waere der erste gefundene Access Point statt des staerksten.
  WiFi.setScanMethod(WIFI_ALL_CHANNEL_SCAN);
  WiFi.setSortMethod(WIFI_CONNECT_AP_BY_SIGNAL);
  if (!cfg.ssid.length()) return startAp();
  WiFi.mode(WIFI_STA);
  WiFi.begin(cfg.ssid.c_str(), cfg.wifiPass.c_str());
  wifiLostSince = millis();
}

// Ein neues WLAN gilt erst, wenn sich das Go-Programm darueber gemeldet hat.
// Bis dahin steht es nur im Arbeitsspeicher: Auch ein Stromausfall bringt das
// alte zurueck.
static struct {
  bool active;
  String oldSsid, oldPass;
  uint32_t since, ipSince, lastTry;
} wifiTry;

static void wifiSwitch(const String &ssid, const String &pass) {
  cfg.ssid = ssid;
  cfg.wifiPass = pass;
  WiFi.disconnect();
  delay(200);
  WiFi.begin(cfg.ssid.c_str(), cfg.wifiPass.c_str());
}

static void wifiTryStart(const String &ssid, const String &pass) {
  wifiTry.active = true;
  wifiTry.oldSsid = cfg.ssid;
  wifiTry.oldPass = cfg.wifiPass;
  wifiResult = "try";
  wifiSwitch(ssid, pass);
  wifiTry.since = wifiTry.lastTry = millis();
  wifiTry.ipSince = 0;
}

static void wifiTryBack(const char *why) {
  wifiTry.active = false;
  wifiResult = why;
  wifiSwitch(wifiTry.oldSsid, wifiTry.oldPass);
  wifiLostSince = millis() | 1;
}

static void wifiTryLoop() {
  uint32_t now = millis();
  if (now - wifiTry.since < 3000) return;  // die alte Verbindung baut sich noch ab
  if (WiFi.status() != WL_CONNECTED) {
    wifiTry.ipSince = 0;
    if (now - wifiTry.since > WIFI_TRY_MS) return wifiTryBack("nowifi");
    if (now - wifiTry.lastTry > 20000) {
      wifiTry.lastTry = now;
      WiFi.begin(cfg.ssid.c_str(), cfg.wifiPass.c_str());
    }
    return;
  }
  if (!wifiTry.ipSince) wifiTry.ipSince = now | 1;
  uint32_t contact = lastTrusted;
  if (contact && (int32_t)(contact - wifiTry.ipSince) > 0) {
    if (!saveSettings(cfg)) return wifiTryBack("nosave");
    wifiTry.active = false;
    wifiLostSince = 0;
    wifiResult = "ok";
  } else if (now - wifiTry.since > WIFI_TRY_MS + WIFI_CONTACT_MS) {
    wifiTryBack("nocontact");
  }
}

// Mehrere Access Points mit demselben Namen: Bleibt der Empfang schwach, nach
// einem deutlich staerkeren suchen und wechseln. Von selbst tut der ESP32 das
// nicht. Suche und Wechsel stoeren die Verbindung kurz, deshalb selten.
static void roamLoop() {
  static uint32_t lastCheck = 0, weakSince = 0, lastScan = 0;
  static bool scanning = false;
  if (scanning) {
    int n = WiFi.scanComplete();
    if (n == WIFI_SCAN_RUNNING && millis() - lastScan < 20000) return;
    scanning = wifiScanning = false;
    int best = -127;
    for (int i = 0; i < n; i++)
      if (WiFi.SSID(i) == cfg.ssid) best = max(best, (int)WiFi.RSSI(i));
    WiFi.scanDelete();
    if (WiFi.status() == WL_CONNECTED && best >= WiFi.RSSI() + ROAM_BETTER_DB) {
      Serial.printf("Access Point mit %d statt %d dBm gefunden\n", best, (int)WiFi.RSSI());
      wifiSwitch(cfg.ssid, cfg.wifiPass);
    }
    return;
  }
  if (millis() - lastCheck < 5000) return;
  lastCheck = millis();
  if (WiFi.status() != WL_CONNECTED || WiFi.RSSI() >= ROAM_WEAK_DBM) {
    weakSince = 0;
    return;
  }
  if (!weakSince) weakSince = millis() | 1;
  if (millis() - weakSince < ROAM_WEAK_MS || (lastScan && millis() - lastScan < ROAM_PAUSE_MS)) return;
  // Bestehende Verbindungen zu Balancern vertragen sich mit der Suche, ein
  // Aufbau oder laufender Austausch weniger.
  if (bleBusy) {
    lastCheck = millis() - 4500;
    return;
  }
  lastScan = millis() | 1;
  wifiScanning = true;
  scanning = wifiScanning = WiFi.scanNetworks(true, false, false, 120) == WIFI_SCAN_RUNNING;
}

static void wifiLoop() {
  static uint32_t lastTry = 0;
  static bool mdns = false;
  static uint32_t connectedSince = 0;
  if (wifiTry.active) return wifiTryLoop();
  // Fest verbunden besteht neue Firmware die Probe erst, wenn sich auch das
  // Go-Programm wieder anmelden konnte.
  bool reachable = !cfg.paired || lastTrusted;
  if (onTrial && !reachable && millis() > TRIAL_FAIL_MS) restartNow(WHY_TRIAL);
  if (!cfg.ssid.length()) {
    if (millis() > TRIAL_OK_MS) trialPassed();
    return;
  }
  if (WiFi.status() == WL_CONNECTED) {
    wifiLostSince = 0;
    if (!connectedSince) connectedSince = millis() | 1;
    if (reachable && millis() - connectedSince > TRIAL_OK_MS) trialPassed();
    // Der Chip kann sich fuer verbunden halten, obwohl nichts mehr ankommt.
    // Meldet sich lange niemand, das WLAN deshalb neu aufbauen.
    if (bleTcpConnected || (rs485Client && rs485Client.connected())) lastContact = millis();
    if (millis() - lastContact > WIFI_REFRESH_MS) {
      lastContact = lastTry = millis();
      WiFi.reconnect();
    }
    if (!mdns) mdns = MDNS.begin(cfg.host.c_str());
    if (!apActive) roamLoop();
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
  row("BMS (RS485)", !cfg.hasPins() ? "<b>Pins noch nicht eingestellt</b>, der Anschluss ist aus"
                     : rs485Client && rs485Client.connected()
                         ? "wird genutzt von " + rs485Client.remoteIP().toString()
                         : String("keine Abfrage aktiv"));
  row("Neey (Bluetooth)",
      freeLeft()  ? "f&uuml;r die Handy-App freigegeben, noch " + String((freeLeft() + 59) / 60) + " min"
      : holdCount ? String(heldReady()) + " von " + String(holdCount) + " dauerhaft verbunden, " +
                        String(linkDrops) + " Abrisse seit dem Start"
                  : String(neeySelected ? "Balancer wird gerade gelesen" : "gerade keiner verbunden"));
  row("Firmware", String(FW_VERSION) + (onTrial ? " (auf Probe, gleich best&auml;tigt)" : ""));
  uint32_t up = uptimeSeconds() / 60;
  row("Laufzeit", String(up / 1440) + " Tage " + String(up / 60 % 24) + " h " + String(up % 60) + " min");
  row("Letzter Start", String(restartText()) + ", " + String(restartLog.count) +
                           " Neustarts seit Strom an");
  row("WLAN", WiFi.status() == WL_CONNECTED
                  ? esc(cfg.ssid) + ", " + WiFi.localIP().toString() + ", " + String(WiFi.RSSI()) + " dBm, Access Point " +
                        WiFi.BSSIDstr()
                  : String("nicht verbunden"));
  row("Freier Speicher", String(ESP.getFreeHeap() / 1024) + " kB (Minimum " +
                             String(ESP.getMinFreeHeap() / 1024) + " kB)");
  row("Gr&ouml;&szlig;ter freier Block", String(largestBlock() / 1024) + " kB (Minimum " +
                                             String(min(minBlock, largestBlock()) / 1024) + " kB)");
  if (cfg.hasPins())
    row("RS485-Anschluss", "RX GPIO" + String(cfg.rxPin) + ", TX GPIO" + String(cfg.txPin) + ", " +
                               String(cfg.baud) + " Baud");
  row("RS485 Bytes", "gesendet " + String(rs485Tx) + ", empfangen " + String(rs485Rx));
  row("Zugriff", cfg.paired ? "<b>fest mit dem Go-Programm verbunden</b>, hier nur Anzeige" :
                 cfg.key.length() ? "mit Schl&uuml;ssel gesch&uuml;tzt" : "offen f&uuml;r alle im Netz");
  h += "</table><p>Die Seite aktualisiert sich alle 5 Sekunden.<p>";
  h += cfg.paired ? "Einstellungen und Update gehen nur noch im Go-Programm. L&ouml;sen: dort auf "
                    "&bdquo;Verbindung l&ouml;sen&ldquo;, oder hier den Taster BOOT (IO0) im Betrieb 10 "
                    "Sekunden halten, oder f&uuml;nfmal hintereinander den Strom f&uuml;r etwa 4 Sekunden "
                    "einschalten."
                  : "<a href=/setup>Einstellungen und Update</a>";
  web.sendHeader("Refresh", "5");
  web.send(200, "text/html", h);
}

static void finish(int code, const String &text) {
  web.send(code, "text/html", String(PAGE_HEAD) + "<p>" + text + "<p><a href=/>Zur&uuml;ck</a>");
}

// Fest verbunden aendert nur noch das Go-Programm etwas.
static bool locked() {
  if (cfg.paired) finish(403, "Dieses Gateway ist fest mit dem Go-Programm verbunden. &Auml;ndern geht nur dort.");
  return cfg.paired;
}

static void pageSetup() {
  if (locked() || !authorized()) return;
  lastContact = millis();
  String h;
  h.reserve(4096);
  h = PAGE_HEAD;
  h += "<p>Am einfachsten: hier nur das WLAN eintragen und danach im Go-Programm unter "
       "&bdquo;Einrichten&ldquo; auf &bdquo;Verbinden&ldquo; dr&uuml;cken. Alles Weitere geht dann dort."
       "<form method=post action=/save>";
  auto field = [&](const char *label, const char *name, const String &value, const char *extra) {
    h += "<label>" + String(label) + "<input name=" + name + " value=\"" + esc(value) + "\" " + extra + "></label>";
  };
  field("WLAN-Name", "ssid", cfg.ssid, "maxlength=32 required");
  field("WLAN-Passwort (leer = unver&auml;ndert)", "wpass", "", "type=password maxlength=63");
  field("Name im Netz", "host", cfg.host, "maxlength=31 pattern='[A-Za-z0-9\\-]+'");
  h += "<p>RS485-Pins: Das BMS wird erst gelesen, wenn beide eingetragen sind. Leer bleibt der "
       "Anschluss aus. Platine ESP32_Relay X1: RX 35, TX 33, nicht 16, dort h&auml;ngt das Relais.";
  field("RS485 RX-Pin (GPIO)", "rx", cfg.hasPins() ? String(cfg.rxPin) : String(""), "type=number");
  field("RS485 TX-Pin (GPIO)", "tx", cfg.hasPins() ? String(cfg.txPin) : String(""), "type=number");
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

static void actionSave() {
  if (locked() || !authorized()) return;
  bool noPins = !web.arg("rx").length() && !web.arg("tx").length();
  int rx = noPins ? NO_PIN : web.arg("rx").toInt(), tx = noPins ? NO_PIN : web.arg("tx").toInt();
  long baud = web.arg("baud").toInt();
  if (!noPins && (!usablePin(rx, false) || !usablePin(tx, true) || rx == tx))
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
  if (!saveSettings(cfg))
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
    flashBusy = updateAllowed = !cfg.paired && web.authenticate("admin", cfg.devPass.c_str());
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
    flashBusy = updateAllowed = false;
  }
}

static void actionUpdate() {
  if (locked() || !authorized()) return;
  bool ok = updateAllowed && Update.isFinished() && !Update.hasError();
  flashBusy = updateAllowed = false;
  if (!ok) return finish(500, "Update fehlgeschlagen, die alte Firmware bleibt aktiv.");
  finish(200, "Update eingespielt. Das Gateway startet neu.");
  restartPending = WHY_UPDATE;
}

// ------------------------------------------------------------------ Verwaltung
//
//   GET  /manage    offen: Version, Name, ob schon verbunden, boot und ctr
//   POST /pair      Schluesselaustausch in zwei Schritten (pub, dann proof)
//   POST /manage    verschluesselter Befehl, siehe runCommand
//   POST /firmware  neue Firmware, vorher mit cmd=firmware angekuendigt
//
// boot wechselt mit jedem Start, ctr mit jedem Befehl. Beide stecken im Zweck
// der Nachricht, deshalb laesst sich keine ein zweites Mal verwenden.

static std::string bootId;
static uint32_t commandCount = 1;
static pairing::Exchange exchange;
static std::string pendingKey;  // ausgehandelt, aber noch nicht benutzt
static uint32_t exchangeAt = 0, pendingAt = 0;
static uint8_t pairFailures = 0;
static uint32_t pairLockedAt = 0;
static String wifiWanted, wifiWantedPass;
static bool helloSoon = false;

static struct {
  bool armed;      // angekuendigt
  bool receiving;  // Daten laufen ein
  bool done;       // vollstaendig und geprueft
  uint32_t at, size, got;
  std::string sha;
  mbedtls_sha256_context hash;
} fwUpload;

static void manageInfo() {
  lastContact = millis();
  std::string out = "fw=" FW_VERSION;
  out += "\nname=BMS-Gateway-" + std::string(chipSuffix().c_str());
  out += "\nstate=" + std::string(cfg.paired ? "paired" : cfg.key.length() ? "key" : "free");
  out += "\nownpass=" + std::string(cfg.devPass == DEFAULT_PASSWORD ? "0" : "1");
  out += "\nboot=" + bootId + "\nctr=" + std::to_string(commandCount) + "\n";
  web.send(200, "text/plain", out.c_str());
}

static void pairStep() {
  lastContact = millis();
  if (cfg.paired) return web.send(409, "text/plain", "paired");
  if (pairFailures >= 5 && millis() - pairLockedAt < 60000) return web.send(429, "text/plain", "wait");
  if (web.hasArg("pub")) {
    pendingKey.clear();
    if (!exchange.begin(web.arg("pub").c_str(), randomBytes)) return web.send(400, "text/plain", "pub");
    exchangeAt = millis();
    return web.send(200, "text/plain", exchange.pub.c_str());
  }
  if (exchange.transcript.empty() || millis() - exchangeAt > 30000) return web.send(400, "text/plain", "expired");
  bool ok = pairing::same(web.arg("proof").c_str(), exchange.proof("go", cfg.devPass.c_str()));
  std::string answer = exchange.proof("esp", cfg.devPass.c_str());
  if (ok) {
    pendingKey = exchange.key();
    pendingAt = millis();
    pairFailures = 0;
  } else {
    if (pairFailures >= 5) pairFailures = 0;
    if (++pairFailures >= 5) pairLockedAt = millis();
  }
  exchange.transcript.clear();  // jeder Versuch braucht einen neuen Austausch
  web.send(ok ? 200 : 403, "text/plain", ok ? answer.c_str() : "password");
}

// Merkt sich, wo das Go-Programm zu finden ist. Im Flash steht es nur, wenn es
// sich geaendert hat, und hoechstens alle 10 Minuten neu.
static void rememberPeer(uint32_t ip, uint16_t port1, uint16_t port2) {
  static uint32_t savedAt = 0;
  static bool dirty = false;
  if (ip && (ip != cfg.peer || (port1 && port1 != cfg.peerPort[0]) || (port2 && port2 != cfg.peerPort[1]))) {
    cfg.peer = ip;
    if (port1) cfg.peerPort[0] = port1;
    if (port2) cfg.peerPort[1] = port2;
    dirty = true;
  }
  if (!dirty || (savedAt && millis() - savedAt < 10UL * 60 * 1000)) return;
  dirty = false;
  savedAt = millis() | 1;
  if (!prefs.begin("gateway", false)) return;
  prefs.putUInt("peer", cfg.peer);
  prefs.putUShort("port1", cfg.peerPort[0]);
  prefs.putUShort("port2", cfg.peerPort[1]);
  prefs.end();
}

static int number(pairing::Fields &f, const char *name) {
  auto it = f.find(name);
  return it == f.end() ? -1 : atoi(it->second.c_str());
}

static std::string statusText() {
  std::string out = "ok=1\nfw=" FW_VERSION "\nname=BMS-Gateway-" + std::string(chipSuffix().c_str());
  auto add = [&](const char *name, const std::string &value) { out += "\n" + std::string(name) + "=" + value; };
  add("ssid", (wifiTry.active ? wifiTry.oldSsid : cfg.ssid).c_str());
  add("host", cfg.host.c_str());
  add("rx", cfg.hasPins() ? std::to_string(cfg.rxPin) : "");
  add("tx", cfg.hasPins() ? std::to_string(cfg.txPin) : "");
  add("baud", std::to_string(cfg.baud));
  add("wifi", wifiResult);
  add("hello", helloResult);
  add("trial", onTrial ? "1" : "0");
  return out + "\n";
}

// Fuehrt einen Befehl aus und liefert die Antwort: "ok=1" oder "error=...".
static std::string runCommand(pairing::Fields &f) {
  const std::string cmd = f["cmd"];
  if (cmd == "status") return statusText();
  if (cmd == "hello") {
    helloResult = "-";
    helloSoon = true;
    return "ok=1\n";
  }
  if (wifiTry.active || wifiWanted.length()) return "error=Gerade wird ein neues WLAN ausprobiert\n";
  if (cmd == "wifi") {
    if (f["ssid"].empty() || f["ssid"].size() > 32 || f["pass"].size() > 63) return "error=WLAN-Angaben ungültig\n";
    wifiWanted = f["ssid"].c_str();
    wifiWantedPass = f["pass"].c_str();
    wifiResult = "try";
    return "ok=1\n";
  }
  if (cmd == "set") {
    Settings next = cfg;
    int rx = number(f, "rx"), tx = number(f, "tx"), baud = number(f, "baud");
    if (!usablePin(rx, false) || !usablePin(tx, true) || rx == tx) return "error=Diese Pins sind nicht nutzbar\n";
    if (baud < 1200 || baud > 115200) return "error=Baudrate ungültig\n";
    if (f["host"].empty() || f["host"].size() > 31) return "error=Name im Netz ungültig\n";
    next.rxPin = rx;
    next.txPin = tx;
    next.baud = baud;
    next.host = f["host"].c_str();
    if (!saveSettings(next)) return "error=Speichern fehlgeschlagen\n";
    trialPassed();  // sonst braechte der Neustart die alte Firmware zurueck
    restartPending = WHY_SETTINGS;
    return "ok=1\n";
  }
  if (cmd == "unpair") {
    Settings next = cfg;
    next.key = "";
    next.paired = false;
    if (!saveSettings(next)) return "error=Speichern fehlgeschlagen\n";
    holdForget();
    trialPassed();
    restartPending = WHY_UNPAIRED;
    return "ok=1\n";
  }
  if (cmd == "firmware") {
    int size = number(f, "size");
    if (onTrial) return "error=Die jetzige Firmware läuft noch auf Probe, bitte eine Minute warten\n";
    if (size <= 0 || (uint32_t)size > ESP.getFreeSketchSpace() || f["sha"].size() != 64) return "error=Firmware passt nicht\n";
    fwUpload.armed = true;
    fwUpload.receiving = fwUpload.done = false;
    fwUpload.at = millis();
    fwUpload.size = size;
    fwUpload.sha = f["sha"];
    return "ok=1\n";
  }
  return "error=Unbekannter Befehl\n";
}

static void manageCommand() {
  lastContact = millis();
  std::string body = web.arg("plain").c_str(), text, nonce;
  std::string order = bootId + ":" + std::to_string(commandCount);
  std::string key = cfg.paired ? cfg.key.c_str() : "";
  bool first = !cfg.paired && !pendingKey.empty() && millis() - pendingAt < 60000;
  if (first) key = pendingKey;
  if (!pairing::open(key, "befehl:" + order, body, text, &nonce)) return web.send(403, "text/plain", "denied");
  commandCount++;
  trusted();
  pairing::Fields f = pairing::parse(text);
  uint32_t ip = (uint32_t)web.client().remoteIP();
  std::string answer;
  if (first) {
    // Der erste gueltige Befehl zeigt, dass auch das Go-Programm den
    // Schluessel hat. Erst jetzt wird die Verbindung dauerhaft.
    Settings next = cfg;
    next.key = key.c_str();
    next.paired = true;
    next.peer = ip;
    next.peerPort[0] = max(0, number(f, "port1"));
    next.peerPort[1] = max(0, number(f, "port2"));
    if (saveSettings(next)) {
      trialPassed();
      restartPending = WHY_PAIRED;
      answer = statusText();
    } else {
      saveSettings(cfg);
      answer = "error=Speichern fehlgeschlagen\n";
    }
    pendingKey.clear();
  } else {
    rememberPeer(ip, max(0, number(f, "port1")), max(0, number(f, "port2")));
    answer = restartPending == WHY_NONE ? runCommand(f) : "error=Das Gateway startet gerade neu\n";
  }
  web.send(200, "text/plain", pairing::seal(key, "antwort:" + order + ":" + nonce, answer, randomBytes).c_str());
}

static void firmwareUpload() {
  HTTPRaw &raw = web.raw();
  esp_task_wdt_reset();
  if (raw.status == RAW_START) {
    fwUpload.receiving = fwUpload.armed && millis() - fwUpload.at < 60000;
    fwUpload.armed = false;
    if (!fwUpload.receiving) return;
    fwUpload.got = 0;
    mbedtls_sha256_init(&fwUpload.hash);
    mbedtls_sha256_starts_ret(&fwUpload.hash, 0);
    if (!Update.begin(fwUpload.size)) fwUpload.receiving = false;
  } else if (!fwUpload.receiving) {
    return;
  } else if (raw.status == RAW_WRITE) {
    fwUpload.got += raw.currentSize;
    mbedtls_sha256_update_ret(&fwUpload.hash, raw.buf, raw.currentSize);
    if (fwUpload.got > fwUpload.size || Update.write(raw.buf, raw.currentSize) != raw.currentSize) {
      Update.abort();
      fwUpload.receiving = false;
    }
  } else if (raw.status == RAW_END) {
    // Erst pruefen, dann scharf schalten: Die Pruefsumme kam verschluesselt.
    std::string sum(32, '\0');
    mbedtls_sha256_finish_ret(&fwUpload.hash, (unsigned char *)&sum[0]);
    fwUpload.receiving = false;
    if (fwUpload.got == fwUpload.size && pairing::same(pairing::toHex(sum), fwUpload.sha)) fwUpload.done = Update.end();
    else Update.abort();
  } else {
    Update.abort();
    fwUpload.receiving = false;
  }
  flashBusy = fwUpload.receiving;
}

static void firmwareDone() {
  bool ok = fwUpload.done;
  fwUpload.done = false;
  web.send(ok ? 200 : 400, "text/plain", ok ? "OK" : "failed");
  if (ok) restartPending = WHY_UPDATE;
}

// Meldet sich beim Go-Programm, wenn das sich nicht von selbst verbindet, zum
// Beispiel weil dieses Gateway eine neue IP-Adresse bekommen hat.
static void helloLoop() {
  static uint32_t aloneSince = 0, last = 0;
  static uint8_t which = 0;
  if (!cfg.paired) return;
  if (bleTcpConnected) rememberPeer(bleTcpPeer, 0, 0);
  if (WiFi.status() != WL_CONNECTED || (bleTcpConnected && !helloSoon)) {
    aloneSince = 0;
    return;
  }
  uint32_t now = millis();
  if (!aloneSince) aloneSince = now | 1;
  if (!helloSoon && (now - aloneSince < 10000 || (last && now - last < HELLO_MS))) return;
  last = now | 1;
  helloSoon = false;
  for (int i = 0; i < 2; i++, which ^= 1) {
    uint16_t port = cfg.peerPort[which];
    if (!cfg.peer || !port) continue;
    WiFiClient client;
    if (!client.connect(IPAddress(cfg.peer), port, 1500)) continue;
    std::string text = "ip=" + std::string(WiFi.localIP().toString().c_str()) + "\nfw=" FW_VERSION "\n";
    std::string body = pairing::seal(cfg.key.c_str(), "meldung", text, randomBytes);
    std::string request = "POST /api/gateway/hello HTTP/1.1\r\nHost: " +
                          std::string(IPAddress(cfg.peer).toString().c_str()) +
                          "\r\nX-BMS: 1\r\nContent-Type: text/plain\r\nConnection: close\r\nContent-Length: " +
                          std::to_string(body.size()) + "\r\n\r\n" + body;
    client.write((const uint8_t *)request.data(), request.size());
    std::string answer;
    for (uint32_t start = millis(); millis() - start < 1500 && answer.size() < 600;) {
      if (client.available()) answer += (char)client.read();
      else if (!client.connected()) break;
      else delay(2);
    }
    client.stop();
    if (answer.find("HELLO-OK") != std::string::npos) {
      helloResult = "ok";
      return;
    }
  }
  helloResult = "failed";
}

// ------------------------------------------------------------ Loesen am Geraet

// Vergisst das Go-Programm und setzt das Passwort der Webseite zurueck. WLAN
// und RS485-Anschluss bleiben.
static void releaseHere() {
  Settings next = cfg;
  if (wifiTry.active) {
    next.ssid = wifiTry.oldSsid;
    next.wifiPass = wifiTry.oldPass;
  }
  next.key = "";
  next.paired = false;
  next.devPass = DEFAULT_PASSWORD;
  saveSettings(next);
  holdForget();
  trialPassed();
  restartNow(WHY_RELEASED);
}

// Taster (GPIO0): nach 10 Sekunden loslassen loest die Verbindung, nach 25
// Sekunden sind alle Einstellungen geloescht.
static void buttonLoop() {
  static uint32_t pressed = 0;
  bool down = digitalRead(BUTTON_PIN) == LOW;
  uint32_t held = pressed ? millis() - pressed : 0;
  if (down && !pressed) {
    pressed = millis() | 1;
  } else if (down && held > BUTTON_ERASE_MS) {
    if (prefs.begin("gateway", false)) {
      prefs.clear();
      prefs.end();
    }
    trialPassed();
    restartNow(WHY_BUTTON);
  } else if (!down) {
    pressed = 0;
    if (held > BUTTON_RELEASE_MS) releaseHere();
  }
}

// Fuer Platinen ohne Taster: fuenfmal hintereinander nur kurz einschalten.
//
// Der Stromausfall loescht den Arbeitsspeicher, also muss im Flash mitgezaehlt
// werden. Das geschieht in einem eigenen Sektor im sonst ungenutzten
// SPIFFS-Bereich, damit die Einstellungen dabei nie angefasst werden: Jeder
// Start haengt ein Wort an, nach 10 Sekunden Betrieb eines mehr. Geloescht wird
// der Sektor erst, wenn er voll ist. Nur echtes Einschalten zaehlt, nicht
// Absturz, Watchdog oder Unterspannung.
static const uint32_t MARK_START = 0x54524154, MARK_RUNNING = 0x4E55524E, MARK_FREE = 0xFFFFFFFF;
static const uint32_t MARKS = SPI_FLASH_SEC_SIZE / 4;
static const esp_partition_t *markPart = nullptr;
static uint32_t markBase = 0, markNext = 0;
static uint8_t shortStarts = 0;  // Starts seit dem letzten normalen Betrieb

static void marksInit() {
  markPart = esp_partition_find_first(ESP_PARTITION_TYPE_DATA, ESP_PARTITION_SUBTYPE_DATA_SPIFFS, nullptr);
  if (!markPart || markPart->size < SPI_FLASH_SEC_SIZE) {
    markPart = nullptr;
    return;
  }
  markBase = markPart->size - SPI_FLASH_SEC_SIZE;
  uint32_t part[64];
  bool free = false, foreign = false;
  for (uint32_t at = 0; at < MARKS; at += 64) {
    if (esp_partition_read(markPart, markBase + at * 4, part, sizeof(part)) != ESP_OK) {
      markPart = nullptr;
      return;
    }
    for (uint32_t word : part) {
      if (word == MARK_FREE) {
        free = true;
        continue;
      }
      if (free || (word != MARK_START && word != MARK_RUNNING)) foreign = true;
      markNext++;
      shortStarts = word == MARK_START ? shortStarts + 1 : 0;
    }
  }
  if (foreign) {  // Reste einer anderen Firmware: vor dem ersten Eintrag loeschen
    shortStarts = 0;
    markNext = MARKS;
  }
}

static void mark(uint32_t word) {
  if (!markPart) return;
  if (markNext >= MARKS) {
    if (esp_partition_erase_range(markPart, markBase, SPI_FLASH_SEC_SIZE) != ESP_OK) return;
    markNext = 0;
    // Den bisherigen Zaehlerstand mitnehmen.
    for (uint8_t i = 1; word == MARK_START && i < shortStarts; i++)
      esp_partition_write(markPart, markBase + 4 * markNext++, &word, 4);
  }
  esp_partition_write(markPart, markBase + 4 * markNext++, &word, 4);
}

static void powerLoop() {
  static uint8_t step = 0;
  uint32_t now = esp_timer_get_time() / 1000;
  if (step == 0 && now > POWER_COUNT_MS) {
    if (esp_reset_reason() == ESP_RST_POWERON) {
      step = 1;
      shortStarts++;
      mark(MARK_START);
      if (shortStarts >= POWER_CYCLES) releaseHere();  // der Neustart beendet das Zaehlen
    } else {
      step = 2;
      if (shortStarts) mark(MARK_RUNNING);
    }
  } else if (step == 1 && now > POWER_STABLE_MS) {
    step = 2;
    shortStarts = 0;
    mark(MARK_RUNNING);
  }
}

// ----------------------------------------------------------------------- Start

void setup() {
  Serial.begin(115200);
  restartInit();
  trialInit();
  loadSettings();
  holdLoad();
  marksInit();
  pinMode(BUTTON_PIN, INPUT_PULLUP);
  Serial.printf("\n%s, Reset-Grund %d\n", FW_MARKER, (int)esp_reset_reason());

  // Haengt ein Task laenger als WDT_SECONDS, startet der Chip von selbst neu.
  esp_task_wdt_init(WDT_SECONDS, true);
  esp_task_wdt_add(nullptr);

  if (cfg.hasPins()) {
    rs485.setRxBufferSize(2048);
    rs485.begin(cfg.baud, SERIAL_8N1, cfg.rxPin, cfg.txPin);
  }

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
  bootId = randomHex(8);
  web.on("/manage", HTTP_GET, manageInfo);
  web.on("/manage", HTTP_POST, manageCommand);
  web.on("/pair", HTTP_POST, pairStep);
  web.on("/firmware", HTTP_POST, firmwareDone, firmwareUpload);
  web.begin();
}

void loop() {
  static uint32_t lastReport = 0;
  esp_task_wdt_reset();
  wifiLoop();
  rs485Loop();
  web.handleClient();
  buttonLoop();
  powerLoop();
  helloLoop();
  heapLoop();
  if (wifiWanted.length()) {
    delay(1000);  // die Antwort soll noch ankommen
    wifiTryStart(wifiWanted, wifiWantedPass);
    wifiWanted = "";
  }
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
