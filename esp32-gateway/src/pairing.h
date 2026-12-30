// Verschluesselung zwischen ESP32 und Go-Programm (Gegenstueck:
// server/internal/gateway/pairing.go). Braucht nur mbedTLS, kein Arduino.
//
// Verbinden: Beide tauschen oeffentliche Schluessel (ECDH, P-256) aus. Der
// gemeinsame Schluessel geht dabei nie durchs Netz. Mit dem Passwort der
// ESP32-Webseite weisen sich beide gegenseitig aus.
//
// Danach ist jede Nachricht mit AES-256-GCM verschluesselt. "zweck" bindet sie
// an ihre Aufgabe und Reihenfolge, damit sie sich nicht wiederholen laesst.
#pragma once

#include <mbedtls/ecdh.h>
#include <mbedtls/ecp.h>
#include <mbedtls/gcm.h>
#include <mbedtls/md.h>

#include <map>
#include <string>

namespace pairing {

// Zufallsquelle, wie mbedTLS sie erwartet.
typedef int (*Random)(void *, unsigned char *, size_t);

inline std::string toHex(const std::string &data) {
  static const char *digits = "0123456789abcdef";
  std::string out;
  out.reserve(data.size() * 2);
  for (unsigned char c : data) {
    out += digits[c >> 4];
    out += digits[c & 15];
  }
  return out;
}

inline bool fromHex(const std::string &hex, std::string &out) {
  auto digit = [](char c) {
    return c >= '0' && c <= '9' ? c - '0' : c >= 'a' && c <= 'f' ? c - 'a' + 10 : -1;
  };
  out.clear();
  if (hex.size() % 2) return false;
  out.reserve(hex.size() / 2);
  for (size_t i = 0; i < hex.size(); i += 2) {
    int hi = digit(hex[i]), lo = digit(hex[i + 1]);
    if (hi < 0 || lo < 0) return false;
    out += (char)(hi << 4 | lo);
  }
  return true;
}

// HMAC-SHA256, 32 Bytes. Leer bei einem Fehler.
inline std::string hmac(const std::string &key, const std::string &message) {
  unsigned char out[32];
  if (mbedtls_md_hmac(mbedtls_md_info_from_type(MBEDTLS_MD_SHA256), (const unsigned char *)key.data(),
                      key.size(), (const unsigned char *)message.data(), message.size(), out) != 0)
    return "";
  return std::string((char *)out, sizeof(out));
}

// Vergleich, dessen Dauer nichts ueber den Inhalt verraet.
inline bool same(const std::string &a, const std::string &b) {
  unsigned char diff = a.size() != b.size() || a.empty();
  for (size_t i = 0; i < a.size() && i < b.size(); i++) diff |= a[i] ^ b[i];
  return diff == 0;
}

static const size_t NONCE_LEN = 12, TAG_LEN = 16;

// Verschluesselt text. Ergebnis: Hex aus Nonce, Daten und Pruefwert.
inline std::string seal(const std::string &key, const std::string &purpose, const std::string &text, Random rnd) {
  std::string aes = hmac(key, "verwaltung"), out(NONCE_LEN + text.size() + TAG_LEN, '\0');
  unsigned char *p = (unsigned char *)&out[0];
  if (aes.empty() || rnd(nullptr, p, NONCE_LEN) != 0) return "";
  mbedtls_gcm_context gcm;
  mbedtls_gcm_init(&gcm);
  bool ok = mbedtls_gcm_setkey(&gcm, MBEDTLS_CIPHER_ID_AES, (const unsigned char *)aes.data(), 256) == 0 &&
            mbedtls_gcm_crypt_and_tag(&gcm, MBEDTLS_GCM_ENCRYPT, text.size(), p, NONCE_LEN,
                                      (const unsigned char *)purpose.data(), purpose.size(),
                                      (const unsigned char *)text.data(), p + NONCE_LEN, TAG_LEN,
                                      p + NONCE_LEN + text.size()) == 0;
  mbedtls_gcm_free(&gcm);
  return ok ? toHex(out) : "";
}

// Prueft und entschluesselt. nonce kommt in den Zweck der Antwort.
inline bool open(const std::string &key, const std::string &purpose, const std::string &hex, std::string &text,
                 std::string *nonce = nullptr) {
  std::string raw, aes = hmac(key, "verwaltung");
  if (key.empty() || aes.empty() || !fromHex(hex, raw) || raw.size() < NONCE_LEN + TAG_LEN) return false;
  size_t len = raw.size() - NONCE_LEN - TAG_LEN;
  const unsigned char *p = (const unsigned char *)raw.data();
  std::string out(len + 1, '\0');  // nie leer, mbedTLS braucht einen gueltigen Zeiger
  mbedtls_gcm_context gcm;
  mbedtls_gcm_init(&gcm);
  bool ok = mbedtls_gcm_setkey(&gcm, MBEDTLS_CIPHER_ID_AES, (const unsigned char *)aes.data(), 256) == 0 &&
            mbedtls_gcm_auth_decrypt(&gcm, len, p, NONCE_LEN, (const unsigned char *)purpose.data(), purpose.size(),
                                     p + NONCE_LEN + len, TAG_LEN, p + NONCE_LEN, (unsigned char *)&out[0]) == 0;
  mbedtls_gcm_free(&gcm);
  if (!ok) return false;
  out.resize(len);
  text = out;
  if (nonce) *nonce = toHex(raw.substr(0, NONCE_LEN));
  return true;
}

// Nachrichten bestehen aus Zeilen "name=wert".
typedef std::map<std::string, std::string> Fields;

inline Fields parse(const std::string &text) {
  Fields out;
  for (size_t at = 0; at < text.size();) {
    size_t end = text.find('\n', at);
    if (end == std::string::npos) end = text.size();
    size_t eq = text.find('=', at);
    if (eq != std::string::npos && eq < end) out[text.substr(at, eq - at)] = text.substr(eq + 1, end - eq - 1);
    at = end + 1;
  }
  return out;
}

// Ein laufender Schluesselaustausch auf der Seite des ESP32.
struct Exchange {
  std::string transcript;  // beide oeffentlichen Schluessel und das gemeinsame Geheimnis
  std::string pub;         // eigener oeffentlicher Schluessel, Hex

  // Rechnet mit dem oeffentlichen Schluessel des Go-Programms (Hex, unkomprimiert).
  bool begin(const std::string &peerHex, Random rnd) {
    transcript.clear();
    std::string peer;
    if (!fromHex(peerHex, peer) || peer.size() != 65 || peer[0] != 4) return false;
    mbedtls_ecp_group grp;
    mbedtls_mpi d, z;
    mbedtls_ecp_point own, other;
    mbedtls_ecp_group_init(&grp);
    mbedtls_mpi_init(&d);
    mbedtls_mpi_init(&z);
    mbedtls_ecp_point_init(&own);
    mbedtls_ecp_point_init(&other);
    unsigned char buf[65], secret[32];
    size_t len = 0;
    bool ok = mbedtls_ecp_group_load(&grp, MBEDTLS_ECP_DP_SECP256R1) == 0 &&
              mbedtls_ecp_point_read_binary(&grp, &other, (const unsigned char *)peer.data(), peer.size()) == 0 &&
              mbedtls_ecp_check_pubkey(&grp, &other) == 0 &&
              mbedtls_ecdh_gen_public(&grp, &d, &own, rnd, nullptr) == 0 &&
              mbedtls_ecdh_compute_shared(&grp, &z, &other, &d, rnd, nullptr) == 0 &&
              mbedtls_ecp_point_write_binary(&grp, &own, MBEDTLS_ECP_PF_UNCOMPRESSED, &len, buf, sizeof(buf)) == 0 &&
              len == sizeof(buf) && mbedtls_mpi_write_binary(&z, secret, sizeof(secret)) == 0;
    if (ok) {
      pub = toHex(std::string((char *)buf, sizeof(buf)));
      transcript = peerHex + ":" + pub + ":" + toHex(std::string((char *)secret, sizeof(secret)));
    }
    mbedtls_ecp_point_free(&own);
    mbedtls_ecp_point_free(&other);
    mbedtls_mpi_free(&d);
    mbedtls_mpi_free(&z);
    mbedtls_ecp_group_free(&grp);
    return ok;
  }

  // Beweist, dass who ("go" oder "esp") das Passwort und das Geheimnis kennt.
  std::string proof(const std::string &who, const std::string &password) const {
    return toHex(hmac(password, who + ":" + transcript));
  }

  // Der dauerhafte Schluessel, 64 Zeichen.
  std::string key() const { return toHex(hmac(transcript, "bms-gateway")); }
};

}  // namespace pairing
