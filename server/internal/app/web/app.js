'use strict';

const $ = (id) => document.getElementById(id);
let state = null;      // letzter Stand vom Server
let draft = null;      // bearbeitete Einrichtung
let found = {neey: null, bms: null};
let searchFor = null;  // zum Suchen gewähltes BMS-Protokoll, '' = automatisch
const debug = {minutes: '15', device: '', problem: '', values: ''}; // Angaben zur Aufzeichnung
let events = null;     // Protokoll, nur solange die Seite offen ist
let loginNeeded = false; // ohne Anmeldung gibt es nichts zu sehen
let access = null;     // bearbeiteter Passwortschutz
let esp = null;        // Gateway-Karte: gefundener ESP32, seine Einstellungen, Eingaben
let neey = null;       // bearbeitete Neey-Einstellungen
let history = null;    // gemerkter BMS-Verlauf {address, only, limit, cells, data}
let settings = null;   // BMS-Einstellungen {address, read, stored, list}

// Baut Elemente; Texte landen immer als Text, nie als HTML.
function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k in e && k !== 'list') e[k] = v;
    else e.setAttribute(k, v);
  }
  e.append(...children.flat(Infinity).filter((c) => c !== null && c !== undefined && c !== false));
  return e;
}
const num = (v, digits) => v.toLocaleString(locale(), {minimumFractionDigits: digits, maximumFractionDigits: digits});
const row = (name, value) => [el('dt', {}, name), el('dd', {}, value)];

async function api(method, path, body) {
  const file = body instanceof Blob;
  const r = await fetch('api/' + path, {
    method, headers: {'X-BMS': '1', 'Content-Type': file ? 'application/octet-stream' : 'application/json'},
    body: body === undefined || file ? body : JSON.stringify(body),
  });
  const data = await r.json();
  if (r.status === 401) {
    loginNeeded = true;
    render(true);
  }
  if (!r.ok) throw new Error(srv(data.error));
  return data;
}

function notice(text) {
  $('notice').textContent = text;
  $('notice').hidden = !text;
}

let running = false; // eine Aktion wartet auf ihr Ergebnis

async function action(button, text, work) {
  button.disabled = true;
  running = true;
  notice(text);
  let result;
  try {
    result = await work() || '';
  } catch (e) {
    result = tr('Fehler: ') + e.message;
  }
  running = false;
  notice(result);
  button.disabled = false;
}

function age(time) {
  const s = Math.max(0, Math.round((new Date(state.now) - new Date(time)) / 1000));
  if (s < 90) return tr`vor ${s} s`;
  if (s < 5400) return tr`vor ${Math.round(s / 60)} min`;
  return tr`zuletzt ${new Date(time).toLocaleString(locale())}`;
}
const isOld = (time, seconds) => new Date(state.now) - new Date(time) > Math.max(30, seconds * 4) * 1000;

function packName(address) {
  const n = state.config.pack_names.find((p) => p.address === address);
  return n && n.name ? n.name : tr`Akku ${address}`;
}

// ------------------------------------------------------------------- Akkus

function cellTable(bmsCells, neeyCells, balancing) {
  const n = Math.max(bmsCells.length, neeyCells ? neeyCells.voltages.length : 0);
  const base = bmsCells.length ? bmsCells : neeyCells.voltages;
  const active = base.filter((v) => v > 0);
  const min = Math.min(...active), max = Math.max(...active);
  const rows = [];
  for (let i = 0; i < n; i++) {
    const v = base[i];
    // Balken zeigt die Lage zwischen niedrigster und hoechster Zelle.
    const bar = el('div', {className: 'bar'});
    bar.style.width = (v > 0 ? 6 + 94 * (max > min ? (v - min) / (max - min) : 1) : 0) + '%';
    const mark = max > min && v === max ? ' max' : max > min && v === min ? ' min' : '';
    rows.push(el('tr', {className: balancing.includes(i + 1) ? 'balancing' : ''},
      el('td', {}, String(i + 1), el('span', {className: 'muted'}, mark)),
      bmsCells.length ? el('td', {className: 'num'}, bmsCells[i] === undefined ? '–' : num(bmsCells[i], 3)) : null,
      neeyCells ? el('td', {className: 'num'}, neeyCells.voltages[i] === undefined ? '–' : num(neeyCells.voltages[i], 3)) : null,
      neeyCells ? el('td', {className: 'num'}, neeyCells.resistances[i] === undefined ? '–' : num(neeyCells.resistances[i] * 1000, 0)) : null,
      el('td', {className: 'barcell'}, bar)));
  }
  return el('div', {className: 'wide'}, el('table', {className: 'cells'},
    el('thead', {}, el('tr', {}, el('th', {}, tr('Zelle')),
      bmsCells.length ? el('th', {className: 'num'}, 'BMS (V)') : null,
      neeyCells ? el('th', {className: 'num'}, tr('Neey (V)')) : null,
      neeyCells ? el('th', {className: 'num'}, tr('Leitung (mΩ)')) : null,
      el('th', {}, tr('Lage')))),
    el('tbody', {}, rows)));
}

const duration = (s) => s >= 48 * 3600 ? tr`${Math.floor(s / 86400)} Tage ${Math.floor(s / 3600) % 24} h`
  : tr`${Math.floor(s / 3600)} h ${Math.floor(s / 60) % 60} min`;

// Zellwerte wie auf der Statusseite der Neey-App.
function neeyVoltages(c) {
  const v = c.voltages.filter((x) => x > 0);
  if (!v.length) return '–';
  const min = Math.min(...v), max = Math.max(...v);
  return tr`${num(min, 3)} bis ${num(max, 3) + '\u00a0V'}, Mittel ${num(v.reduce((a, b) => a + b) / v.length, 3) + '\u00a0V'}, Differenz ${num((max - min) * 1000, 0) + '\u00a0mV'}`;
}

function balancerPart(b) {
  const ref = state.config.balancers.find((r) => r.mac === b.mac);
  const parts = [el('h3', {}, 'Neey ' + (ref.name || b.mac))];
  if (b.error) parts.push(el('p', {className: 'alert'}, tr('Balancer: ') + srv(b.error)));
  if (b.cells) {
    const c = b.cells, s = b.settings;
    if (c.errors) parts.push(el('p', {className: 'alert'}, c.errors.map(srv).join(', ')));
    parts.push(el('dl', {className: isOld(b.updated, state.config.neey_seconds) ? 'stale' : ''},
      row(tr('Zustand'), srv(c.status)),
      row(tr('Alarme'), c.errors ? tr`${c.errors.length} (siehe oben)` : tr('keine (Zellen, Messleitungen, Temperaturen normal)')),
      row(tr('Gesamtspannung'), num(c.total, 2) + ' V'),
      row(tr('Zellen'), neeyVoltages(c)),
      row(tr('Ausgleichsstrom'), num(c.current, 2) + ' A'),
      row(tr('Temperatur'), c.temps.map((t) => num(t, 1)).join(' / ') + ' °C'),
      s && row(tr('Ausgleich (Equalizing)'), s.enabled ? tr('eingeschaltet') : tr('ausgeschaltet')),
      s && row(tr('Zellen (Qty)'), String(s.cell_count)),
      s && row(tr('Startdifferenz (Startup DifVol)'), num(s.trigger_v, 3) + ' V'),
      s && row(tr('Max. Strom (Max EquCur)'), num(s.max_current_a, 3) + ' A'),
      s && row(tr('Stopp unter (StopVol)'), num(s.sleep_v, 3) + ' V'),
      s && row(tr('Start ab (RunVol)'), num(s.start_v, 3) + ' V'),
      s && row(tr('Kapazität (Soc)'), num(s.capacity_ah, 0) + ' Ah'),
      s && row(tr('Akkutyp (BatType)'), srv(s.battery_type)),
      s && row(tr('Summer (Buzzer)'), srv(s.buzzer)),
      b.info && row(tr('Gerät'), `${b.info.model}, ${b.info.hardware}, ${b.info.software}`),
      c.uptime_s !== null && row(tr('Läuft seit (RunTime)'), duration(c.uptime_s)),
      b.info && row(tr('Betriebszeit gesamt'), tr`${duration(b.info.runtime_s)}, ${b.info.power_ons} Mal eingeschaltet`),
      b.info && b.info.date && row(tr('Hergestellt'), srv(b.info.date.replace(/^(\d{4})(\d\d)(\d\d)$/, '$3.$2.$1'))),
      b.link && row(tr('Bluetooth'), b.link === 'on' ? tr('dauerhaft verbunden') : state.neey_free ? tr('freigegeben') : tr('wird neu verbunden')),
      row(tr('Gelesen'), age(b.updated))));
  } else if (!b.error) {
    parts.push(el('p', {className: 'muted'}, tr('Wird gelesen …')));
  }
  return parts;
}

const driverInfo = (id) => state.drivers.find((d) => d.id === id);

// Manche BMS nennen nur einen Teil der Kapazitätswerte; 0 heißt unbekannt.
function capacity(p) {
  const full = p.full_ah > 0 ? tr` von ${num(p.full_ah, 1)}` : '';
  const design = p.design_ah > 0 ? tr` (Nennwert ${num(p.design_ah, 0)} Ah)` : '';
  return full || p.remaining_ah > 0 ? `${num(p.remaining_ah, 1)}${full} Ah${design}` : '–';
}

// Fasst "Zellen 1", "Zellen 2" ... zu einer Zeile zusammen.
function temperatures(temps) {
  const groups = new Map();
  for (const t of temps) {
    const name = t.name.replace(/ \d+$/, '');
    groups.set(name, [...(groups.get(name) || []), num(t.value, 1)]);
  }
  return [...groups].map(([name, values]) => el('div', {}, `${srv(name)} ${values.join(' / ')} °C`));
}

function packCard(p) {
  const balancers = state.balancers.filter((b) =>
    state.config.balancers.find((r) => r.mac === b.mac).pack === p.address);
  const neey = balancers.find((b) => b.cells);
  const old = isOld(p.updated, state.config.bms_seconds);
  const cells = p.cells.filter((v) => v > 0);
  const spread = cells.length ? (Math.max(...cells) - Math.min(...cells)) * 1000 : 0;
  const onoff = (v) => v === null ? '–' : v ? tr('ein') : tr('aus');
  return el('section', {className: 'card'},
    el('div', {className: 'top'}, el('h2', {}, packName(p.address)),
      el('span', {className: old ? 'bad' : 'muted'}, (old ? tr('veraltet, ') : p.overheard ? tr('mitgelesen ') : '') + age(p.updated))),
    el('div', {className: old ? 'stale' : ''},
      el('div', {className: 'big'},
        el('div', {}, el('strong', {}, num(p.soc, 0) + ' %'), ' ', el('span', {}, tr('Ladestand'))),
        el('div', {}, el('strong', {}, num(p.voltage, 2) + ' V')),
        el('div', {}, el('strong', {}, num(p.current, 2) + ' A'), ' ',
          el('span', {}, p.current < 0 ? tr('Entladen') : p.current > 0 ? tr('Laden') : '')),
        el('div', {}, el('strong', {}, num(spread, 0) + ' mV'), ' ', el('span', {}, tr('Zellunterschied')))),
      p.protections && el('p', {className: 'alert'}, tr('Schutz aktiv: ') + p.protections.map(srv).join(', ')),
      p.warnings && el('p', {className: 'alert'}, tr('Warnung: ') + p.warnings.map(srv).join(', ')),
      el('dl', {},
        row(tr('Kapazität'), capacity(p)),
        p.soh !== null && row(tr('Zustand (SOH)'), num(p.soh, 0) + ' %'),
        row(tr('Zyklen'), String(p.cycles)),
        row(tr('Laden / Entladen'), onoff(p.charge_mos) + ' / ' + onoff(p.discharge_mos)),
        p.balancer_active !== undefined && row(tr('Ausgleich im BMS'), p.balancer_active ? tr('läuft') : tr('ruht')),
        p.max_charge_a !== null && row(tr('Erlaubter Strom'), tr`Laden ${num(p.max_charge_a, 0)} A, Entladen ${num(p.max_discharge_a, 0)} A`),
        p.temps && row(tr('Temperaturen'), temperatures(p.temps)))),
    cellTable(p.cells, neey ? neey.cells : null, p.balancing || []),
    balancers.map(balancerPart));
}

// Ab Firmware 0.3.1 bleibt RS485 aus, bis jemand die Pins einträgt.
const noPins = () => state.gateway && state.gateway.rs485 === '0';

function viewPacks() {
  if (!state.config.gateway) {
    return [el('div', {className: 'card'}, el('h2', {}, tr('Noch nicht eingerichtet')),
      el('p', {}, tr('Trage zuerst die IP-Adresse des ESP32 ein und suche dann nach BMS und Balancern.')),
      el('p', {}, el('a', {href: '#einrichten'}, tr('Zur Einrichtung'))))];
  }
  const errors = Object.entries(state.bms_errors).map(([a, text]) =>
    el('p', {className: 'alert'}, tr`BMS-Adresse ${a}: ${srv(text)}`));
  const driver = driverInfo(state.config.driver);
  if (driver && !driver.tested && state.packs.length) {
    errors.push(el('p', {className: 'alert'}, tr`${srv(driver.name)} ist noch an keinem echten BMS getestet. Bitte vergleiche die Werte mit der App oder Software des Herstellers.`));
  }
  const packs = state.packs.map(packCard);
  const shown = new Set(state.packs.map((p) => p.address));
  const loose = state.balancers.filter((b) => {
    const pack = state.config.balancers.find((r) => r.mac === b.mac).pack;
    return pack === null || !shown.has(pack);
  });
  for (const b of loose) {
    packs.push(el('section', {className: 'card'}, balancerPart(b),
      b.cells ? cellTable([], b.cells, []) : null));
  }
  if (!packs.length && !errors.length) {
    errors.push(el('p', {className: 'muted'}, state.config.driver ? tr('Warte auf Messwerte …') : tr('Noch kein BMS eingerichtet.')));
  }
  return [noPins() ? el('p', {className: 'alert'}, tr('Am ESP32 sind die RS485-Pins noch nicht eingestellt, deshalb wird kein BMS gelesen. '),
    state.config.gateway_paired ? el('a', {href: '#einrichten'}, tr('Unter „Einrichten“ eintragen')) : tr('Trage sie auf der Webseite des ESP32 unter „Einstellungen und Update“ ein.')) : null,
    state.neey_free ? el('p', {className: 'alert'}, tr`Bluetooth ist für die Handy-App freigegeben, noch ${minutesLeft()}. So lange kommen von den Balancern keine neuen Werte, und jeder in Reichweite kann sich mit ihnen verbinden.`) : null,
    state.paused ? el('p', {className: 'alert'}, (state.sniff.active ? tr('Das Programm hört am RS485 nur mit und fragt nicht selbst ab.') : tr('Die BMS-Abfrage ist pausiert.')) + tr(' Unter „Einrichten“ kannst du sie fortsetzen.')) : null,
    ...recentEvents(), ...errors, el('div', {className: 'packs'}, packs), eventsPart()].filter(Boolean);
}

const eventTime = (e) => new Date(e.time).toLocaleString(locale());

// Auffälligkeiten der letzten 24 Stunden stehen oben, alle anderen nur in der Liste.
function recentEvents() {
  const recent = state.events.filter((e) => new Date(state.now) - new Date(e.time) < 24 * 3600e3);
  if (!recent.length) return [];
  const [e] = recent;
  return [el('p', {className: 'alert'}, `${packName(e.address)}, ${eventTime(e)}: ${srv(e.text)}.` +
    (recent.length > 1 ? tr` Weitere ${recent.length - 1} in den letzten 24 Stunden, siehe unten.` : ''))];
}

function eventsPart() {
  if (!state.events.length) return null;
  return el('section', {className: 'card events'}, el('h2', {}, tr('Neustarts und SOC-Sprünge')),
    el('p', {className: 'muted'}, tr('Ein Sprung heißt: Der Ladestand hat sich stärker geändert, als der gemessene Strom erklärt. Auch ein Abgleich beim Vollladen oder ein von Hand gesetzter Wert erscheint hier.')),
    el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, [tr('Zeit'), tr('Akku'), tr('Was')].map((h) => el('th', {}, h)))),
      el('tbody', {}, state.events.map((e) => el('tr', {}, el('td', {}, eventTime(e)), el('td', {}, packName(e.address)), el('td', {}, srv(e.text))))))));
}

// ---------------------------------------------------------------- BMS-Verlauf

const historyMessages = (e) => [...e.faults.map((t) => tr('Störung: ') + srv(t)), ...e.protections.map((t) => tr('Schutz: ') + srv(t)), ...e.alarms.map((t) => tr('Alarm: ') + srv(t))];

const HISTORY_FIRST = 100, HISTORY_MORE = 500; // Zeilen in der Tabelle

// Holt den gemerkten Verlauf vom Programm, das BMS wird dabei nicht gefragt.
async function loadHistory(change) {
  const mine = history = {only: false, cells: false, from: '', to: '', limit: HISTORY_FIRST, data: null, ...history, error: '', loading: true, ...change};
  try {
    mine.data = await api('GET', `history/${mine.address}?limit=${mine.limit}&only=${mine.only ? 1 : 0}&from=${mine.from}&to=${mine.to}`);
  } catch (e) {
    mine.data = null;
    mine.error = e.message;
  }
  mine.loading = false;
  if (history === mine && location.hash === '#verlauf') render(true);
}
const historyOf = (address) => loadHistory({address, limit: HISTORY_FIRST, data: null});

function viewHistory() {
  const driver = driverInfo(state.config.driver);
  if (driver && !driver.history) return [el('div', {className: 'card'}, el('h2', {}, tr('Verlauf im BMS')), el('p', {}, tr`Bei ${srv(driver.name)} kann das Programm den Verlauf noch nicht auslesen.`))];
  const addresses = state.packs.map((p) => p.address);
  if (addresses.length && (!history || !addresses.includes(history.address))) {
    historyOf(state.history.running ? state.history.address : addresses[0]);
  }
  const busy = state.history.running;
  const start = (all) => (e) => action(e.target, '', async () => {
    await api('POST', 'history/' + history.address + (all ? '?all=1' : ''));
    await refresh();
    render(true);
  });
  const has = history && history.data && history.data.read;
  const save = async (change) => {
    try {
      await api('PUT', 'config', {...state.config, ...change});
      if (draft) Object.assign(draft, change);
      await refresh();
    } catch (e) {
      notice(tr('Fehler: ') + e.message);
      render(true);
    }
  };
  const locked = state.access.level < 2;
  const daily = check(tr('Einmal am Tag von selbst lesen, bei allen Akkus'), {on: state.config.history_daily}, 'on', null, (on) => save({history_daily: on}));
  daily.querySelector('input').disabled = locked;
  const keep = el('label', {}, tr('Gelesene Einträge aufbewahren'), el('select', {id: 'history-keep', disabled: locked, onchange: (e) => save({history_months: Number(e.target.value)})},
    [[3, tr('3 Monate')], [12, tr('1 Jahr')], [-1, tr('für immer')]].map(([value, text]) => el('option', {value, selected: state.config.history_months === value}, text))));
  const card = el('section', {className: 'card'}, el('h2', {}, tr('Verlauf im BMS')),
    el('p', {}, tr('Liest die Einträge, die das BMS selbst gespeichert hat, wie „History records“ in der Gobel-Software. Das verändert nichts im BMS, und die normale Abfrage läuft weiter. Gelesene Einträge merkt sich das Programm, auch wenn das BMS sie längst überschrieben hat.')),
    el('div', {className: 'row'}, el('label', {}, tr('Akku'), el('select', {disabled: busy, onchange: (e) => historyOf(Number(e.target.value))}, addresses.map((a) =>
      el('option', {value: a, selected: history && history.address === a}, packName(a))))),
    busy ? el('button', {onclick: (e) => action(e.target, '', async () => { await api('POST', 'history/' + state.history.address + '/stop'); })}, tr('Abbrechen'))
      : el('button', {className: 'main', disabled: !addresses.length, onclick: start(false)}, has ? tr('Neue Einträge lesen') : tr('Verlauf lesen')),
    !busy && has ? el('button', {onclick: start(true)}, tr('Alle neu lesen')) : null,
    !busy && has ? el('button', {onclick: (e) => action(e.target, '', saveHistory)}, tr('Als CSV speichern')) : null),
    el('p', {id: 'history-status', role: 'status'}),
    busy ? el('progress', {id: 'history-progress'}) : null,
    daily, el('p', {className: 'muted'}, tr('Sinnvoll, wenn du einem Problem nachgehst: Das BMS behält nur die letzten 500 Einträge, das können wenige Tage sein. Alle Einträge zu lesen dauert einige Minuten, nur die neuen meist Sekunden.')),
    el('div', {className: 'row'}, keep), el('p', {className: 'muted'}, tr('Gilt für alle Akkus. Ältere Einträge löscht das Programm beim nächsten Lesen aus seinem Speicher. Was noch im BMS steht, bleibt immer erhalten.')));
  return [el('div', {className: 'setup'}, card), historyTable()].filter(Boolean);
}

function historyTable() {
  if (!history) return null;
  if (history.error) return el('p', {className: 'alert'}, history.error);
  if (!history.data) return null;
  if (history.data.waiting) return el('p', {className: 'muted'}, tr('Warte auf eine Antwort dieses Akkus, dann erscheint sein gemerkter Verlauf.'));
  if (!history.data.read) return el('p', {className: 'muted'}, tr('Der Verlauf dieses Akkus wurde noch nie gelesen.'));
  const {data} = history;
  const list = data.entries;
  const count = history.cells ? Math.max(0, ...data.entries.map((e) => (e.cells || []).length)) : 0;
  const n = (v, digits) => el('td', {className: 'num'}, num(v, digits));
  const temps = (t) => (t || []).map((v) => num(v, 0)).join(' / ');
  const head = (text, right) => el('th', {className: right ? 'num' : ''}, text);
  const older = data.matches - list.length;
  return el('section', {className: 'card history'}, el('h2', {}, tr`${packName(history.address)}, zuletzt gelesen ${new Date(data.read).toLocaleString(locale())}`),
    el('p', {className: 'muted'}, tr`${num(data.total, 0)} Einträge gemerkt, Zeiten laut Uhr im BMS.` + (history.from || history.to ? tr` Im gewählten Zeitraum: ${num(data.matches, 0)}${history.only ? tr(' mit Alarm, Schutz oder Störung') : ''}.` : '')),
    data.gap ? el('p', {className: 'alert'}, (data.missing ? tr`${data.missing} Einträge ließen sich auch nach mehreren Versuchen nicht lesen.` : tr('Das letzte Lesen wurde vorzeitig beendet.')) + tr(' Dazwischen können Einträge fehlen, deshalb liest das Programm beim nächsten Mal alle.')) : null,
    data.refused ? el('p', {className: 'muted'}, tr`${data.refused} Einträge hat das BMS beim letzten Lesen abgelehnt. Die Gründe stehen im Protokoll.`) : null,
    historyRange(),
    check(tr('Nur Einträge mit Alarm, Schutz oder Störung'), history, 'only', () => loadHistory({limit: HISTORY_FIRST})),
    check(tr('Alle Zellspannungen zeigen'), history, 'cells', () => render(true)),
    list.length ? el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, head(tr('Zeit')), head(tr('Meldungen')), head(tr('Spannung (V)'), 1), head(tr('Strom (A)'), 1), head(tr('Rest (Ah)'), 1), head(tr('Voll (Ah)'), 1),
        head(tr('Zelle max. (V)'), 1), head(tr('Zelle min. (V)'), 1), head(tr('Unterschied (mV)'), 1), head(tr('Zellen (°C)')), head('MOSFET (°C)'), head(tr('Umgebung (°C)')),
        Array.from({length: count}, (_, i) => head('Z' + (i + 1), 1)))),
      el('tbody', {}, list.map((e) => el('tr', {}, el('td', {}, historyTime(e)), el('td', {className: historyMessages(e).length ? 'text' : 'muted'}, historyMessages(e).join(', ') || tr('keine')),
        n(e.voltage, 2), n(e.current, 2), n(e.remaining_ah, 1), n(e.full_ah, 1), n(e.max_cell, 3), n(e.min_cell, 3), n((e.max_cell - e.min_cell) * 1000, 0),
        el('td', {}, temps(e.cell_temps)), el('td', {}, temps(e.mos_temps)), el('td', {}, temps(e.ambient_temps)),
        Array.from({length: count}, (_, i) => el('td', {className: 'num'}, e.cells && e.cells[i] !== undefined ? num(e.cells[i], 3) : '–')))))))
      : el('p', {}, history.only ? tr('In keinem Eintrag steht ein Alarm, ein Schutz oder eine Störung.') : history.from || history.to ? tr('In diesem Zeitraum gibt es keine Einträge.') : tr('Keine Einträge.')),
    older > 0 ? el('div', {className: 'row'}, el('button', {onclick: (e) => action(e.target, '', () => loadHistory({limit: history.limit + HISTORY_MORE}))}, tr('Ältere zeigen')), el('span', {className: 'muted'}, tr`${num(older, 0)} weitere`)) : null);
}

// Zeitraum fuer Tabelle und CSV-Datei. Erst der Knopf wendet ihn an, sonst
// wuerde die Seite schon waehrend des Tippens neu aufgebaut.
function historyRange() {
  const pick = history.pick = history.pick || {from: history.from, to: history.to};
  const show = (from, to) => notice('') || loadHistory({from, to, pick: null, limit: HISTORY_FIRST});
  return el('form', {className: 'row', onsubmit: (e) => {
    e.preventDefault();
    if (pick.from && pick.to && pick.to < pick.from) return notice(tr('Das Datum „bis“ liegt vor „von“.'));
    show(pick.from, pick.to);
  }}, field(tr('Von'), pick, 'from', {type: 'date'}), field(tr('Bis'), pick, 'to', {type: 'date'}), el('button', {}, tr('Zeitraum anzeigen')),
  history.from || history.to ? el('button', {type: 'button', onclick: () => show('', '')}, tr('Alle anzeigen')) : null,
  el('span', {className: 'muted'}, tr('Gilt auch für die CSV-Datei.')));
}

const historyTime = (e) => srv(e.time.replace(/^(\d{4})-(\d\d)-(\d\d)/, '$3.$2.$1'));

function historyStatus() {
  const e = $('history-status');
  if (!e || !history) return;
  const h = state.history;
  if (historyStatus.running && !h.running) { // fertig: Ergebnis holen
    historyStatus.running = false;
    historyOf(h.address);
  }
  if (h.running && !historyStatus.running) { // auch von einem anderen Browser gestartet
    historyStatus.running = true;
    if (history.address !== h.address) historyOf(h.address);
    return render(true);
  }
  if ($('history-progress')) {
    if (h.all) {
      $('history-progress').max = h.total || 1;
      $('history-progress').value = h.done;
    }
  }
  const added = h.added === 1 ? tr('1 neuer Eintrag') : tr`${num(h.added, 0)} neue Einträge`;
  e.textContent = h.running ? (!h.total ? tr('Anzahl der Einträge wird abgefragt …') : h.all ? tr`${packName(h.address)}: ${h.done} von ${h.total} Einträgen gelesen …` : tr`${packName(h.address)}: ${added} gelesen …`)
    : h.address !== history.address || !h.finished ? '' : h.error ? srv(h.error) + (h.added ? tr` (${added} gespeichert)` : '') : h.added ? tr`${added} gespeichert.` : tr('Keine neuen Einträge.');
  e.className = h.error ? 'bad' : '';
  if (history.data && history.data.waiting && !history.loading) loadHistory();
}

// Trennzeichen und Komma so, wie es die Tabellenkalkulation in dieser Sprache erwartet.
async function saveHistory() {
  const {entries} = await api('GET', `history/${history.address}?limit=0&from=${history.from}&to=${history.to}`); // alle im Zeitraum, auch die nicht gezeigten
  const most = (key) => entries.reduce((n, e) => Math.max(n, (e[key] || []).length), 0);
  const groups = [[tr('Zelle'), 'cells', 'V', 3], [tr('Zelltemperatur'), 'cell_temps', '°C', 1], ['MOSFET', 'mos_temps', '°C', 1], [tr('Umgebung'), 'ambient_temps', '°C', 1]].map((g) => [...g, most(g[1])]);
  const comma = num(0.5, 1)[1], separator = comma === ',' ? ';' : ',';
  const plain = (v, digits) => v === undefined ? '' : v.toFixed(digits).replace('.', comma);
  const lines = [[tr('Zeit (Uhr des BMS)'), tr('Spannung (V)'), tr('Strom (A)'), tr('Restkapazität (Ah)'), tr('Vollkapazität (Ah)'), tr('Höchste Zelle (V)'), tr('Niedrigste Zelle (V)'), tr('Alarm'), tr('Schutz'), tr('Störung'),
    ...groups.flatMap(([name, , unit, , count]) => Array.from({length: count}, (_, i) => `${name} ${i + 1} (${unit})`)), tr('Rohdaten')]];
  for (const e of entries) {
    lines.push([e.time, plain(e.voltage, 3), plain(e.current, 2), plain(e.remaining_ah, 2), plain(e.full_ah, 2), plain(e.max_cell, 3), plain(e.min_cell, 3),
      e.alarms.map(srv).join(', '), e.protections.map(srv).join(', '), e.faults.map(srv).join(', '),
      ...groups.flatMap(([, key, , digits, count]) => Array.from({length: count}, (_, i) => plain((e[key] || [])[i], digits))), e.raw]);
  }
  const url = URL.createObjectURL(new Blob(['\ufeff' + lines.map((l) => l.map((v) => String(v).includes(separator) ? `"${v}"` : v).join(separator)).join('\r\n') + '\r\n'], {type: 'text/csv'}));
  el('a', {href: url, download: `bms-verlauf-adresse-${history.address}${history.from && '-von-' + history.from}${history.to && '-bis-' + history.to}.csv`}).click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

// ----------------------------------------------------------- BMS-Einstellungen

// Holt die gemerkten Einstellungen vom Programm, das BMS wird dabei nicht gefragt.
async function loadSettings(address) {
  const mine = settings = {address, list: null, stored: true, loading: true, error: ''};
  try {
    Object.assign(mine, await api('GET', 'settings/' + address));
  } catch (e) {
    mine.error = e.message;
  }
  mine.loading = false;
  if (settings === mine && location.hash === '#einstellungen') render(true);
}

// Haken, der das Ändern für einen Akku erlaubt. Ohne den Hauptschalter bleibt er grau.
function bmsWriteCheck(address) {
  const box = check(tr`Ändern bei ${packName(address)} erlauben`, {on: state.bms_write && state.config.bms_write.includes(address)}, 'on', null, (on) => action(box.firstChild, '', async () => {
    try {
      await api('PUT', `bms/${address}/write`, {on});
    } finally {
      await refresh();
      await loadSettings(address);
      render(true);
    }
    return on ? tr('Ändern ist jetzt erlaubt. Bitte jetzt „Neu lesen“ anklicken.') : tr('Ändern ist wieder gesperrt.');
  }));
  box.firstChild.disabled = !state.bms_write || state.access.level < 2;
  return el('div', {}, box, state.bms_write ? null : el('p', {className: 'muted'},
    rich('Der Hauptschalter ist aus. Zum Einschalten in der docker-compose.yml unter „environment:“ die Zeile {0} eintragen und „docker-compose up -d“ ausführen. Ohne Docker das Programm so starten: {1}',
      el('code', {}, 'BMS_WRITE: "yes"'), el('code', {}, 'BMS_WRITE=yes ./bms-balancer'))));
}

function viewSettings() {
  const addresses = state.packs.map((p) => p.address);
  if (addresses.length && !settings) loadSettings(addresses[0]);
  const select = el('select', {id: 'address', onchange: (e) => loadSettings(Number(e.target.value))}, addresses.map((a) =>
    el('option', {value: a, selected: settings && settings.address === a}, packName(a))));
  if (settings && settings.edit) return [el('div', {className: 'setup'}, bmsEditor(settings.edit))];
  const has = settings && settings.list;
  const card = el('div', {className: 'card'}, el('h2', {}, tr('Einstellungen im BMS')),
    el('p', {}, tr('Liest alle beschriebenen Einstellungen und merkt sie sich. Das Lesen verändert nichts. Gruppen, Reihenfolge und Einheiten sind wie in der Gobel-Software.')),
    el('div', {className: 'row'}, el('label', {}, tr('Akku'), select),
      el('button', {className: 'main', disabled: !addresses.length, onclick: (e) => action(e.target, tr('Einstellungen werden gelesen, das dauert bis zu einer halben Minute.'), async () => {
        const address = Number(select.value);
        settings = {address, ...await api('POST', 'settings/' + address)};
        render(true);
      })}, has ? tr('Neu lesen') : tr('Einstellungen lesen')),
      has && el('button', {onclick: saveSettings}, tr('Als Datei speichern'))),
    has ? el('p', {}, el('strong', {}, tr('Stand: ') + new Date(settings.read).toLocaleString(locale())),
      settings.stored ? tr('. Gemerkte Werte. Wurde seitdem etwas am BMS geändert, zum Beispiel mit der Gobel-Software, bitte neu lesen. Auch die Uhr und der Balancing-Zustand sind von damals.') : '') : null);
  if (settings && state.config.driver === 'rn') card.append(bmsWriteCheck(settings.address));
  const result = settings && settings.result ? el('div', {className: 'setup'}, bmsResult(settings.result)) : null;
  if (!has) {
    if (settings) card.append(settings.error ? el('p', {className: 'alert'}, settings.error) : el('p', {className: 'muted'}, settings.waiting ? tr('Warte auf eine Antwort dieses Akkus, dann erscheinen seine gemerkten Werte.') : settings.loading ? '' : tr('Die Einstellungen dieses Akkus wurden noch nie gelesen.')));
    return [result, card].filter(Boolean);
  }
  // Einen Grund, der für alle Blöcke gilt, nur einmal nennen.
  const locks = new Set(settings.list.filter((s) => s.edits || s.clock || s.locked).map((s) => s.locked || ''));
  const locked = locks.size === 1 ? [...locks][0] : '';
  card.append(el('p', {className: 'muted'}, (locked ? srv(locked) + '. ' : '') +
    tr('Stromgrenzen, Kurzschlussschutz, Akku-Aufbau, Kommunikation, Wechselrichter und Kalibrierung lassen sich hier absichtlich nicht ändern.')));
  return [result, card, state.config.driver === 'rn' && gobelView(settings.list, locked), rawTable(settings.list)].flat(Infinity).filter(Boolean);
}

const shown = (text) => el('dd', {}, text);

// gobelView zeigt die Einstellungen in den Gruppen der Gobel-Software und
// darunter, was es nur hier gibt.
function gobelView(list, locked) {
  const blocks = new Map(list.map((s) => [s.code, s]));
  const used = new Map(); // Code -> gezeigte Felder
  const pages = GOBEL.map((p) => el('section', {className: 'gobel'},
    el('h2', {}, p.page, el('span', {className: 'muted'}, tr(p.name))),
    p.rows.map((groups) => el('div', {className: 'groups' + (groups.length < 4 ? ' few' : '')}, groups.map((g) => {
      const s = blocks.get(g.code);
      if (!s) return null;
      const values = new Map((s.values || []).map((v) => [v.name, v.value]));
      used.set(g.code, new Set(s.error ? [] : g.rows.map((r) => r[1])));
      return el('div', {className: 'card group'}, el('h3', {}, g.title, el('span', {className: 'muted'}, srv(s.name))),
        s.error ? el('p', {className: 'muted'}, srv(s.error))
          : !s.values ? el('p', {className: 'muted'}, tr('Unerwarteter Aufbau, siehe Rohdaten unten.'))
          : el('dl', {}, g.rows.map(([label, name, text]) => {
            const value = values.get(name);
            if (value === undefined) return [el('dt', {}, label), shown(tr('fehlt'))];
            const same = gobelValue(value, label);
            const explain = srv(text || name) + (same === value ? '' : ', ' + srv(value));
            return [el('dt', {}, label, el('small', {}, explain)), shown(srv(same))];
          })),
        g.note ? el('p', {className: 'muted'}, tr(g.note)) : null,
        s.locked && s.locked === locked ? null : bmsChange(s));
    })))));
  // A0, A1 und A3 wiederholen nur Version und Seriennummern von oben.
  const extra = list.filter((s) => !s.code.startsWith('A')).map((s) => {
    const known = used.get(s.code);
    const values = (s.values || []).filter((v) => !known || !known.has(v.name));
    return values.length ? el('div', {className: 'card group'}, el('h3', {}, srv(s.name), el('span', {className: 'muted'}, s.code)),
      el('dl', {}, values.map((v) => [el('dt', {}, srv(v.name)), shown(srv(v.value))]))) : null;
  });
  return [pages, el('section', {className: 'gobel'}, el('h2', {}, tr('Nur hier'), el('span', {className: 'muted'}, tr('zeigt die Gobel-Software nicht'))),
    el('p', {className: 'muted'}, tr('„(vermutet)“ heißt: aus Lage und Wert geschlossen, nicht belegt.')),
    el('div', {className: 'groups flow'}, extra))];
}

function rawTable(list) {
  return el('details', {className: 'card'}, el('summary', {}, tr('Alle Blöcke mit Rohdaten')),
    el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, [tr('Code'), tr('Name'), tr('Werte'), tr('Rohdaten')].map((h) => el('th', {}, h)))),
      el('tbody', {}, list.map((s) => el('tr', {},
        el('td', {}, s.code), el('td', {}, srv(s.name)),
        el('td', {className: s.error ? 'muted' : ''}, srv(s.error) || [(s.values || []).map((v) => el('div', {}, `${srv(v.name)}: ${srv(v.value)}`)),
          s.note && el('div', {className: 'muted'}, srv(s.note))]),
        el('td', {className: 'raw'}, s.raw)))))));
}

// Knopf zum Ändern eines Blocks oder der Grund, warum es noch nicht geht.
function bmsChange(s) {
  if (s.locked) return el('div', {className: 'muted'}, srv(s.locked));
  if (!s.edits && !s.clock) return null;
  if (state.access.level < 2) return el('div', {className: 'muted'}, tr('Zum Ändern bitte unter „Einrichten“ anmelden.'));
  return el('button', {onclick: (e) => action(e.target, '', async () => {
    const backups = s.clock ? [] : (await api('GET', `bms/${settings.address}/backups`)).filter((b) => b.code === s.code);
    settings.result = null;
    settings.edit = {block: s, backups, review: !!s.clock, values: Object.fromEntries((s.edits || []).map((f) => [f.name, f.value]))};
    render(true);
    scrollTo(0, 0);
  })}, s.clock ? tr('Uhr stellen') : tr('Ändern'));
}

function bmsResult(r) {
  return el('section', {className: 'card'}, el('h2', {}, tr('Ergebnis')), el('p', {className: r.ok ? '' : 'alert'}, srv(r.message)),
    (r.items || []).length ? el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, [tr('Einstellung'), tr('Vorher'), tr('Gewünscht'), tr('Jetzt im BMS')].map((h) => el('th', {}, h)))),
      el('tbody', {}, r.items.map((i) => el('tr', {}, el('td', {}, srv(i.name)), el('td', {}, srv(i.old)), el('td', {}, srv(i.wanted)),
        el('td', {className: i.ok ? '' : 'bad'}, srv(i.actual) || tr('unbekannt'))))))) : null);
}

function bmsEditor(edit) {
  const {block, values} = edit;
  const fields = block.edits || [];
  const changed = fields.filter((f) => Math.abs(values[f.name] - f.value) > 1e-9);
  const back = () => { settings.edit = null; notice(''); render(true); };
  const title = `${srv(block.name)}, ${packName(settings.address)}`;
  if (edit.review) {
    const cancel = el('button', {onclick: () => { if (block.clock) back(); else { edit.review = false; render(true); } }}, tr('Zurück'));
    return el('section', {className: 'card'}, el('h2', {}, block.clock ? tr('Uhr stellen') : tr('Änderungen prüfen')),
      el('p', {}, block.clock
        ? tr`Die Uhr im BMS (${title}) wird auf die Zeit dieses Geräts gestellt, jetzt ${new Date().toLocaleTimeString(locale(), {timeStyle: 'short'})} Uhr. Schutzwerte ändern sich dabei nicht.`
        : tr`Diese Werte werden in das BMS geschrieben (${title}):`),
      block.clock ? null : el('div', {className: 'wide'}, el('table', {},
        el('thead', {}, el('tr', {}, [tr('Einstellung'), tr('Bisher'), tr('Neu')].map((h) => el('th', {}, h)))),
        el('tbody', {}, changed.map((f) => el('tr', {}, el('td', {}, srv(f.name)), el('td', {}, fieldText(f, f.value)),
          el('td', {}, el('strong', {}, fieldText(f, values[f.name])))))))),
      el('p', {className: 'muted'}, tr('Das Programm sichert vorher die bisherigen Werte und liest das BMS danach zur Kontrolle neu aus. Das dauert bis zu zwei Minuten. Die Gobel-Software darf dabei nicht verbunden sein.')),
      el('div', {className: 'row'}, el('button', {className: 'main', onclick: (e) => {
        cancel.disabled = true;
        action(e.target, tr('Wird geschrieben und zurückgelesen. Bitte warten …'), async () => {
          const {address} = settings;
          let result;
          try {
            result = await api('PUT', 'bms/' + address, {code: block.code, raw: block.raw, offset: -new Date().getTimezoneOffset(),
              values: Object.fromEntries(changed.map((f) => [f.name, values[f.name]]))});
          } finally {
            cancel.disabled = false;
          }
          settings.edit = null;
          settings.result = result;
          render(true);
          scrollTo(0, 0);
          try {
            settings = {address, result, ...await api('POST', 'settings/' + address)};
          } catch (err) {
            settings = null;
            throw new Error(srv(result.message) + tr(' Die Einstellungen ließen sich danach nicht neu lesen: ') + err.message);
          } finally {
            render(true);
          }
          return result.ok ? tr('Geschrieben und geprüft.') : tr('Bitte das Ergebnis ansehen.');
        });
      }}, block.clock ? tr('Uhr jetzt stellen') : tr('Jetzt in das BMS schreiben')), cancel));
  }
  return [el('form', {className: 'card', onsubmit: (e) => {
    e.preventDefault();
    edit.review = changedNow();
    notice(edit.review ? '' : tr('Du hast noch nichts geändert.'));
    render(true);
  }}, el('h2', {}, title),
  el('p', {className: 'muted'}, tr('Verstelle Schutzwerte nur, wenn du weißt, was deine Zellen vertragen. Die Grenzen hier passen zu LiFePO4.')),
  el('div', {className: 'fields'}, fields.map((f) => el('label', {}, srv(f.name),
    el('input', {type: 'number', min: Math.min(f.min, f.value), max: Math.max(f.max, f.value), step: 'any', required: true,
      value: values[f.name].toFixed(f.digits), oninput: (e) => { values[f.name] = e.target.valueAsNumber; }}),
    el('span', {className: 'muted'}, tr`${num(f.min, f.digits)} bis ${num(f.max, f.digits)} ${f.unit}`)))),
  el('div', {className: 'row'}, el('button', {className: 'main', type: 'submit'}, tr('Änderungen prüfen')),
    el('button', {type: 'button', onclick: back}, tr('Abbrechen')))),
  edit.backups.length ? el('section', {className: 'card'}, el('h2', {}, tr('Gesicherte frühere Werte')),
    el('p', {className: 'muted'}, tr('Vor jedem Schreiben gesichert. „In das Formular laden“ schreibt noch nichts.')),
    edit.backups.map((b) => el('div', {className: 'backup'},
      el('div', {}, el('strong', {}, new Date(b.time).toLocaleString(locale())), el('div', {className: 'muted'}, srv(b.text))),
      el('button', {onclick: () => {
        for (const f of fields) if (f.name in b.values) values[f.name] = b.values[f.name];
        notice(tr`Werte vom ${new Date(b.time).toLocaleString(locale())} stehen im Formular. Zum Schreiben auf „Änderungen prüfen“ klicken.`);
        render(true);
        scrollTo(0, 0);
      }}, tr('In das Formular laden'))))) : null];

  function changedNow() {
    return fields.some((f) => Math.abs(values[f.name] - f.value) > 1e-9);
  }
}

function saveSettings() {
  const lines = [tr`Gelesen am ${new Date(settings.read).toLocaleString(locale())}`, ...settings.list.map((s) => `${s.code}\t${srv(s.name)}\t${srv(s.error) || s.raw}` +
    (s.values || []).map((v) => `\n\t\t${srv(v.name)}: ${srv(v.value)}`).join(''))];
  const url = URL.createObjectURL(new Blob([lines.join('\n') + '\n'], {type: 'text/plain'}));
  el('a', {href: url, download: `bms-einstellungen-adresse-${settings.address}.txt`}).click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

// ----------------------------------------------------------- Neey-Einstellungen

const balancerName = (b) => {
  const pack = b.pack === null ? '' : packName(b.pack);
  return [b.name || 'Neey ' + b.mac, pack !== b.name && pack].filter(Boolean).join(', ');
};
const fieldText = (f, v) => f.options ? srv(f.options[v]) || 'Code ' + v : num(v, f.digits) + (f.unit ? ' ' + f.unit : '');
const fieldChanged = (f) => Math.abs(neey.values[f.key] - neey.data.values[f.key]) > 1e-9;

async function loadNeey(mac) {
  const mine = neey = {mac, data: null, values: null, review: false, results: null, error: ''};
  try {
    const data = await api('GET', 'neey/' + encodeURIComponent(mac));
    mine.data = data;
    mine.values = {...data.values};
  } catch (e) {
    mine.error = e.message;
  }
  if (neey === mine && location.hash === '#neey') render(true);
}

function neeyResults(list) {
  const failed = list.filter((r) => !r.ok);
  return el('section', {className: 'card'}, el('h2', {}, tr('Ergebnis')),
    el('p', {className: failed.length ? 'alert' : ''}, !failed.length
      ? tr('Alle Änderungen sind geschrieben und wurden aus dem Balancer zurückgelesen.')
      : failed.some((r) => !r.actual)
        ? tr('Das Zurücklesen ist fehlgeschlagen. Es ist nicht sicher, welche Werte im Balancer stehen. Bitte warte kurz, lade neu und vergleiche.')
        : tr('Nicht alle Änderungen sind angekommen. Unten steht, was jetzt im Balancer eingestellt ist.')),
    el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, [tr('Einstellung'), tr('Vorher'), tr('Gewünscht'), tr('Jetzt im Balancer')].map((h) => el('th', {}, h)))),
      el('tbody', {}, list.map((r) => el('tr', {}, el('td', {}, srv(r.name)), el('td', {}, srv(r.old)), el('td', {}, srv(r.wanted)),
        el('td', {className: r.ok ? '' : 'bad'}, srv(r.actual) || tr('unbekannt'))))))));
}

function neeyReview() {
  const changed = neey.data.fields.filter(fieldChanged);
  return el('section', {className: 'card'}, el('h2', {}, tr('Änderungen prüfen')),
    el('p', {}, tr`Diese Werte werden in den Balancer ${balancerName(state.config.balancers.find((b) => b.mac === neey.mac))} geschrieben:`),
    el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, [tr('Einstellung'), tr('Bisher'), tr('Neu')].map((h) => el('th', {}, h)))),
      el('tbody', {}, changed.map((f) => el('tr', {}, el('td', {}, srv(f.name)),
        el('td', {}, fieldText(f, neey.data.values[f.key])), el('td', {}, el('strong', {}, fieldText(f, neey.values[f.key])))))))),
    neey.values.cell_count !== neey.data.values.cell_count
      ? el('p', {className: 'alert'}, tr('Die Zellenzahl muss genau zu den angeschlossenen Zellen passen.')) : null,
    el('p', {className: 'muted'}, tr('Vorher werden die bisherigen Werte gesichert, danach liest das Programm den Balancer zur Kontrolle neu aus. Das dauert bis zu einer Minute. Die Handy-App muss geschlossen sein.')),
    el('div', {className: 'row'},
      el('button', {className: 'main', onclick: (e) => {
        const back = e.target.nextSibling;
        back.disabled = true;
        action(e.target, tr('Wird geschrieben und zurückgelesen. Bitte warten …'), async () => {
          const mac = neey.mac;
          const values = Object.fromEntries(changed.map((f) => [f.key, neey.values[f.key]]));
          let results;
          try {
            results = await api('PUT', 'neey/' + encodeURIComponent(mac), {before: neey.data.values, values});
          } finally {
            back.disabled = false;
          }
          await refresh();
          await loadNeey(mac);
          if (neey) neey.results = results;
          render(true);
          return results.every((r) => r.ok) ? tr('Geschrieben und geprüft.') : tr('Bitte das Ergebnis ansehen.');
        });
      }}, tr('Jetzt in den Balancer schreiben')),
      el('button', {onclick: () => { neey.review = false; render(true); }}, tr('Zurück'))));
}

const minutesLeft = () => state.neey_free > 90 ? tr`${Math.ceil(state.neey_free / 60)} Minuten` : tr`${state.neey_free} Sekunden`;

// Der ESP32 hält die Balancer fest. Für die Handy-App lässt er sie kurz los.
function freePart() {
  return el('section', {className: 'card'}, el('h2', {}, tr('Bluetooth-Verbindung')),
    el('p', {id: 'neey-free-status', role: 'status'}),
    el('div', {className: 'row'}, el('button', {id: 'neey-free', onclick: (e) => action(e.target, state.neey_free ? tr('Wird beendet …') : tr('Wird freigegeben …'), async () => {
      const minutes = state.neey_free ? 0 : 10;
      await api('POST', 'neey-free', {minutes});
      await refresh();
      freeStatus();
      return minutes ? tr('Freigegeben. Jetzt kommst du mit der Handy-App an die Balancer. Schließ sie danach wieder.') : tr('Freigabe beendet.');
    })})));
}

function freeText() {
  if (state.neey_free) return tr`Für die Handy-App freigegeben, noch ${minutesLeft()}. Danach verbindet sich der ESP32 von selbst wieder.`;
  if (!state.gateway) return tr('Der ESP32 ist noch nicht verbunden.');
  if (!state.gateway.maxlinks) return tr('Diese Firmware verbindet jeden Balancer nur kurz zum Lesen. In den Pausen kann sich jeder in Reichweite verbinden. Ab Firmware 0.3.0 hält der ESP32 die Verbindung dauerhaft.');
  const count = (link) => state.balancers.filter((b) => b.link === link).length;
  const held = count('on'), lost = count('off'), rest = count('');
  return tr`Dauerhaft verbunden: ${held} von ${state.balancers.length}. Dort kommt niemand mit der Handy-App heran.`
    + (lost ? tr` ${lost} nicht erreichbar, der ESP32 versucht es weiter.` : '')
    + (rest ? tr` ${rest} ohne Dauerverbindung, weil der ESP32 nur ${state.gateway.maxlinks} gleichzeitig schafft. Sie werden abwechselnd gelesen und sind dazwischen frei.` : '');
}

function freeStatus() {
  if (!$('neey-free')) return;
  $('neey-free-status').textContent = freeText();
  $('neey-free').textContent = state.neey_free ? tr('Jetzt wieder verbinden') : tr('Bluetooth 10 Minuten freigeben');
}

function viewNeey() {
  if (state.access.level < 2) return viewLogin(tr('Zum Konfigurieren ist ein Passwort nötig.'));
  const list = state.config.balancers;
  if (!list.length) {
    return [el('div', {className: 'card'}, el('h2', {}, tr('Neey-Einstellungen')), el('p', {}, tr('Es ist noch kein Balancer eingerichtet.')),
      el('p', {}, el('a', {href: '#einrichten'}, tr('Zur Einrichtung'))))];
  }
  if (!neey || !list.some((b) => b.mac === neey.mac)) loadNeey(list[0].mac);
  if (neey.review) return [el('div', {className: 'setup'}, neeyReview())];
  const body = [];
  if (neey.error) body.push(el('p', {className: 'alert'}, neey.error));
  else if (!neey.data) body.push(el('p', {className: 'muted'}, tr('Wird geladen …')));
  else {
    body.push(el('div', {className: 'fields'}, neey.data.fields.map((f) => {
      if (f.options) {
        return el('label', {}, srv(f.name), el('select', {onchange: (e) => { neey.values[f.key] = Number(e.target.value); }},
          f.options.map((text, i) => i >= f.min || i === neey.values[f.key]
            ? el('option', {value: i, selected: i === neey.values[f.key], disabled: i < f.min}, srv(text)) : null)));
      }
      const range = tr`${num(f.min, f.digits)} bis ${num(f.max, f.digits)}${f.unit ? ' ' + f.unit : ''}`;
      return el('label', {}, srv(f.name), el('input', {type: 'number', min: f.min, max: f.max, step: 10 ** -f.digits, required: true,
        value: neey.values[f.key].toFixed(f.digits), oninput: (e) => { neey.values[f.key] = e.target.valueAsNumber; }}),
        el('span', {className: 'muted'}, range));
    })));
  }
  const buttons = el('div', {className: 'row'},
    neey.data && el('button', {className: 'main', type: 'submit'}, tr('Änderungen prüfen')),
    el('button', {type: 'button', onclick: () => loadNeey(neey.mac)}, tr('Neu laden')));
  const form = el('form', {className: 'card', onsubmit: (e) => {
    e.preventDefault();
    const changed = neey.data.fields.some(fieldChanged);
    notice(changed ? '' : tr('Du hast noch nichts geändert.'));
    neey.review = changed;
    neey.results = changed ? null : neey.results;
    render(true);
  }}, el('h2', {}, tr('Einstellungen im Neey-Balancer')),
  el('div', {className: 'row'}, el('label', {}, tr('Balancer'), el('select', {onchange: (e) => { loadNeey(e.target.value); render(true); }},
    list.map((b) => el('option', {value: b.mac, selected: b.mac === neey.mac}, balancerName(b)))))),
  body, buttons);
  const backups = neey.data && neey.data.backups.length ? el('section', {className: 'card'}, el('h2', {}, tr('Gesicherte frühere Werte')),
    el('p', {className: 'muted'}, tr('Vor jedem Schreiben gesichert. „In das Formular laden“ schreibt noch nichts.')),
    neey.data.backups.map((b) => el('div', {className: 'backup'},
      el('div', {}, el('strong', {}, new Date(b.time).toLocaleString(locale())),
        el('div', {className: 'muted'}, neey.data.fields.map((f) => srv(f.name).replace(/ \(.*/, '') + ' ' + fieldText(f, b.values[f.key])).join(' · '))),
      el('button', {onclick: () => {
        for (const f of neey.data.fields) if (b.values[f.key] >= f.min) neey.values[f.key] = b.values[f.key];
        notice(tr`Werte vom ${new Date(b.time).toLocaleString(locale())} stehen im Formular. Zum Schreiben auf „Änderungen prüfen“ klicken.`);
        render(true);
        scrollTo(0, 0);
      }}, tr('In das Formular laden'))))) : null;
  return [el('div', {className: 'setup'}, neey.results && neeyResults(neey.results), freePart(), form, backups)];
}

// ------------------------------------------------------------------ Einrichten

const saveDraft = async () => {
  await api('PUT', 'config', draft);
  await refresh();
  draft = null;
  render(true);
  return tr('Gespeichert.');
};

function field(label, object, key, attrs) {
  const number = attrs && attrs.type === 'number';
  return el('label', {className: number ? 'short' : ''}, label,
    el('input', {value: object[key], ...attrs, oninput: (e) => { object[key] = number ? Number(e.target.value) : e.target.value; }}));
}

const check = (label, object, key, onchange, save) => el('label', {className: 'check'},
  el('input', {type: 'checkbox', checked: object[key], onchange: (e) => {
    object[key] = e.target.checked;
    if (onchange) onchange();
    if (save) save(e.target.checked);
  }}), label);
const secret = (label, object, key) => field(label, object, key, {type: 'password', autocomplete: 'new-password',
  onfocus: (e) => e.target.select()});

// Anmeldung zum Ansehen oder zum Konfigurieren.
function viewLogin(text) {
  const input = el('input', {type: 'password', autocomplete: 'current-password'});
  const button = el('button', {className: 'main'}, tr('Anmelden'));
  return [el('form', {className: 'card login', onsubmit: (e) => {
    e.preventDefault();
    action(button, tr('Passwort wird geprüft …'), async () => {
      await api('POST', 'login', {password: input.value});
      loginNeeded = false;
      draft = null;
      await refresh();
      render(true);
    });
  }}, el('h2', {}, tr('Anmelden')), el('p', {}, text),
  el('div', {className: 'row'}, el('label', {}, tr('Passwort'), input), button))];
}

function accessPart() {
  if (!access) access = {view: {on: state.access.view, password: ''}, config: {on: state.access.config, password: ''}};
  const part = (key, label) => [check(label, access[key], 'on', () => render(true)),
    access[key].on ? el('div', {className: 'row'}, field(state.access[key] ? tr('Neues Passwort (leer = unverändert)') : tr('Passwort (mindestens 8 Zeichen)'),
      access[key], 'password', {type: 'password', autocomplete: 'new-password'})) : null];
  return el('section', {className: 'card'}, el('h2', {}, tr('7. Passwortschutz')),
    part('view', tr('Passwort zum Ansehen verlangen')),
    part('config', tr('Passwort zum Konfigurieren verlangen')),
    el('p', {className: 'muted'}, access.view.on && !access.config.on
      ? tr('Wer das Passwort zum Ansehen kennt, darf dann auch konfigurieren.')
      : tr('Das Passwort zum Konfigurieren erlaubt auch das Ansehen. Beide dürfen verschieden sein.')),
    el('p', {className: 'muted'}, tr('Speichern meldet alle anderen Browser ab. Die Oberfläche selbst ist nicht verschlüsselt und gehört nur ins Heimnetz.')),
    el('div', {className: 'row'}, el('button', {className: 'main', onclick: (e) => action(e.target, tr('Wird gespeichert …'), async () => {
      await api('PUT', 'access', access);
      access = null;
      await refresh();
      render(true);
      return tr('Passwortschutz gespeichert.');
    })}, tr('Speichern'))));
}

const saveButton = () => el('button', {className: 'main', onclick: (e) => action(e.target, tr('Wird gespeichert …'), saveDraft)}, tr('Speichern'));

function influxPart() {
  const c = draft.influx;
  return el('section', {className: 'card'}, el('h2', {}, tr('5. InfluxDB')),
    el('p', {id: 'influx-status', role: 'status'}),
    check(tr('Messwerte in InfluxDB schreiben'), c, 'enabled'),
    el('div', {className: 'row'},
      el('label', {}, tr('Version'), el('select', {onchange: (e) => { c.version = e.target.value; render(true); }},
        [['1', tr('1.x (z. B. 1.8)')], ['2', '2.x'], ['3', '3 (Core, Enterprise)']].map(([value, text]) =>
          el('option', {value, selected: c.version === value}, text)))),
      field(tr('Adresse'), c, 'url', {placeholder: `http://192.168.1.10:${c.version === '3' ? 8181 : 8086}`}),
      field(c.version === '2' ? tr('Bucket') : tr('Datenbank'), c, 'database', {placeholder: 'bms'}),
      c.version === '2' ? field(tr('Organisation'), c, 'org') : null,
      field(tr('Schreiben alle (s)'), c, 'seconds', {type: 'number', min: 1, max: 3600})),
    el('div', {className: 'row'}, c.version === '1'
      ? [field(tr('Benutzer (falls nötig)'), c, 'user', {autocomplete: 'off'}), secret(tr('Passwort'), c, 'password')]
      : secret(c.version === '2' ? tr('Token') : tr('Token (falls nötig)'), c, 'token')),
    check(tr('Selbst signiertes Zertifikat annehmen (nur bei https)'), c, 'insecure'),
    el('p', {className: 'muted'}, tr('Mit http:// gehen Passwort und Token unverschlüsselt durchs Netz, mit https:// verschlüsselt.')
      + (c.version === '3' ? '' : c.version === '2' ? tr(' Den Bucket muss es schon geben.') : tr(' Die Datenbank muss es schon geben.'))),
    el('div', {className: 'row'}, saveButton()));
}

function mqttPart() {
  const c = draft.mqtt;
  return el('section', {className: 'card'}, el('h2', {}, tr('6. MQTT')),
    el('p', {id: 'mqtt-status', role: 'status'}),
    check(tr('Messwerte an einen MQTT-Broker senden'), c, 'enabled'),
    check(tr('Akkus und Neeys in Home Assistant anlegen (nur Anzeige)'), c, 'home_assistant'),
    el('p', {className: 'muted'}, tr('Für Home Assistant muss hier derselbe Broker stehen wie dort in der Integration „MQTT“.')),
    el('div', {className: 'row'},
      field(tr('IP-Adresse des Brokers'), c, 'host', {placeholder: '192.168.1.20'}),
      field(tr('Port'), c, 'port', {type: 'number', min: 1, max: 65535}),
      field(tr('Thema'), c, 'topic', {placeholder: 'bms-balancer', maxLength: 100}),
      field(tr('Senden alle (s)'), c, 'seconds', {type: 'number', min: 1, max: 3600})),
    el('div', {className: 'row'}, field(tr('Benutzer (falls nötig)'), c, 'user', {autocomplete: 'off'}), secret(tr('Passwort'), c, 'password')),
    check(tr('Verschlüsselt (TLS, meist Port 8883)'), c, 'tls', () => {
      if (c.tls && c.port === 1883) c.port = 8883;
      else if (!c.tls && c.port === 8883) c.port = 1883;
      render(true);
    }),
    check(tr('Selbst signiertes Zertifikat annehmen (beim Victron Cerbo GX nötig)'), c, 'insecure'),
    check(tr('Broker soll sich die letzten Werte merken (Retain)'), c, 'retain'),
    el('p', {className: 'muted'}, tr('Ohne TLS geht das Passwort unverschlüsselt durchs Netz. Das Programm sendet nur eigene Themen und liest nichts vom Broker.')),
    el('div', {className: 'row'}, saveButton()));
}

function outputText(config, s) {
  if (!config.enabled) return [tr('Ausgeschaltet'), 'muted'];
  const waiting = s.buffered ? tr` ${s.buffered} Messpunkte warten.` : '';
  if (s.error) return [srv(s.error) + '.' + waiting, 'bad'];
  return s.ok ? [tr`Läuft, zuletzt ${age(s.ok)}.` + waiting, 'muted'] : [tr('Wartet auf Messwerte …'), 'muted'];
}

// Hört zu, während ein anderes Programm am selben RS485 arbeitet.
function sniffPart() {
  const s = state.sniff;
  return el('div', {}, el('h3', {}, tr('RS485 mithören')),
    el('p', {className: 'muted'}, tr('Zeichnet auf, was andere am RS485 reden, zum Beispiel die Software des BMS-Herstellers. Die eigene Abfrage ist dabei angehalten, das Programm sendet nichts. ') +
      (state.config.driver === 'rn' ? tr('Beim RN150 werden die Nachrichten erklärt.') : tr('Bei diesem BMS-Typ werden die Daten roh gespeichert, erklärt werden sie nur beim RN150.'))),
    s.started ? el('p', {id: 'sniff-status', role: 'status'}) : null,
    el('div', {className: 'row'},
      s.active ? null : el('button', {disabled: !state.config.gateway, onclick: (e) => action(e.target, '', async () => {
        await api('POST', 'sniff');
        await refresh();
        render(true);
        return tr('Mithören läuft. Jetzt das andere Programm benutzen.');
      })}, s.started ? tr('Neu mithören (ersetzt die letzte Aufzeichnung)') : tr('Mithören starten')),
      s.started ? el('button', {className: 'main', onclick: (e) => action(e.target, tr('Datei wird erstellt …'), async () => {
        const {text} = await api('GET', 'sniff');
        const url = URL.createObjectURL(new Blob([text], {type: 'text/plain'}));
        el('a', {href: url, download: 'rs485-mitschnitt.txt'}).click();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
        return tr('Datei gespeichert.');
      })}, tr('Mitschnitt speichern')) : null));
}

function sniffText(s) {
  if (s.error) return [srv(s.error), 'bad'];
  const counts = s.raw ? tr`${s.other} Nachrichten.`
    : tr`${s.other} Nachrichten des anderen Programms samt Antworten, davon ${s.writes} Schreibbefehle. Akkus untereinander: ${s.routine}.`;
  if (!s.active) return [tr('Beendet. ') + counts, 'muted'];
  return [(s.other ? tr`Läuft, letzte ${age(s.last)}. ` : tr('Läuft. ')) + counts + (s.full ? tr(' Der Speicher ist voll, bitte speichern.') : ''), s.other ? '' : 'muted'];
}

// ---- ESP32: fest verbinden, WLAN, Firmware

const espAction = (button, text, work) => action(button, text, async () => {
  const result = await work();
  await refresh();
  if (draft) Object.assign(draft, {gateway: state.config.gateway, gateway_key: state.config.gateway_key, gateway_paired: state.config.gateway_paired});
  render(true);
  return result;
});

async function loadEsp() {
  const mine = esp;
  mine.loading = true;
  try {
    const s = await api('POST', 'gateway/settings');
    mine.settings = {host: s.host, rx: s.rx && Number(s.rx), tx: s.tx && Number(s.tx), baud: Number(s.baud)};
    mine.wifi.ssid = s.ssid;
    mine.name = s.name;
  } catch (e) {
    mine.error = e.message;
  }
  mine.loading = false;
  if (esp === mine && location.hash === '#einrichten') render(true);
}

// Nach dem Klick auf „Verbinden“: Was wurde unter der Adresse gefunden?
function foundPart() {
  const f = esp.found;
  const plain = el('button', {onclick: (e) => action(e.target, tr('Wird gespeichert …'), async () => { esp = null; return saveDraft(); })}, tr('Nur benutzen, ohne feste Verbindung'));
  if (f.old) {
    return el('div', {className: 'found'}, el('p', {}, tr('Dort antwortet ein ESP32, dessen Firmware noch keine feste Verbindung kennt. Nötig ist mindestens 0.2.0.')),
      el('p', {className: 'muted'}, rich('Die Datei {0} aus dem {1} laden und einmal auf der Webseite des ESP32 unter „Einstellungen und Update“ hochladen. Danach hier wieder auf „Verbinden“ drücken.',
        el('strong', {}, 'esp32-firmware-….bin'),
        el('a', {href: 'https://github.com/SvenPausH/BMS-Balancer-LAC/releases/latest', target: '_blank', rel: 'noopener'}, tr('neuesten Release')))),
      el('div', {className: 'row'}, plain));
  }
  const title = tr`${f.name} mit Firmware ${f.firmware} gefunden.`;
  if (f.state === 'paired') {
    return el('div', {className: 'found'}, el('p', {}, title + tr(' Er ist schon fest mit einem Go-Programm verbunden.')),
      el('p', {className: 'muted'}, tr('Bitte dort lösen oder am Gerät: den Taster BOOT (IO0) im Betrieb 10 Sekunden halten und loslassen. Ohne Taster fünfmal hintereinander den Strom für etwa 4 Sekunden einschalten.')));
  }
  return el('form', {className: 'found', onsubmit: (e) => {
    e.preventDefault();
    espAction(e.target.querySelector('.main'), tr('Wird verbunden …'), async () => {
      await api('POST', 'gateway/pair', {gateway: draft.gateway, password: esp.password});
      esp = null;
      return tr('Fest verbunden. Der ESP32 startet kurz neu.');
    });
  }}, el('p', {}, el('strong', {}, title + tr(' Dauerhaft verbinden?'))),
  el('p', {className: 'muted'}, tr('Beide tauschen dann einen Schlüssel aus. Die Webseite des ESP32 zeigt nur noch an, ändern geht nur hier. Lösen lässt sich die Verbindung hier oder am Gerät.')),
  f.own_password ? el('div', {className: 'row'}, field(tr('Passwort der ESP32-Webseite (Benutzer admin)'), esp, 'password', {type: 'password', autocomplete: 'off', required: true})) : null,
  el('div', {className: 'row'}, el('button', {className: 'main', type: 'submit'}, tr('Ja, dauerhaft verbinden')), Object.assign(plain, {type: 'button'})));
}

// Zeilen der Karte „Versionen“: Text und ob es etwas Neues gibt.
function versionTexts() {
  const f = state.firmware, fw = (state.gateway || {}).fw;
  const latest = (v, newer) => newer ? tr`. Neu verfügbar: ${v}.` : v ? tr(', aktuell.') : '.';
  return [[tr`Go-Programm: ${state.version}` + latest(f.program, f.program_newer), f.program_newer],
    [fw ? tr`ESP32-Firmware: ${fw}` + latest(f.latest, f.newer) : tr('ESP32-Firmware: nicht bekannt, der ESP32 ist nicht verbunden.'), fw && f.newer],
    [f.error ? tr`Suche auf GitHub: ${srv(f.error)}.` : f.checked ? tr`Auf GitHub nachgesehen ${age(f.checked)}.` : tr('Noch nicht auf GitHub nachgesehen.'), false]];
}

function versionStatus() {
  if (!$('versions')) return;
  $('versions').replaceChildren(...versionTexts().map(([text, newer], i) =>
    el('p', {className: i === 2 ? 'muted' : ''}, newer ? el('strong', {}, text) : text)));
  $('program-update').hidden = !state.firmware.program_newer;
}

function versionPart() {
  return el('section', {className: 'card'}, el('h2', {}, tr('Versionen und Updates')),
    el('div', {id: 'versions'}),
    el('p', {id: 'program-update', className: 'muted', hidden: true}, rich('Das Go-Programm aktualisierst du dort, wo es läuft: bei Docker mit {0} und {1}, Watchtower macht das von selbst.',
      el('code', {}, 'docker compose pull'), el('code', {}, 'docker compose up -d')), ' ',
      el('a', {href: 'https://github.com/SvenPausH/BMS-Balancer-LAC/releases/latest', target: '_blank', rel: 'noopener'}, tr('Was ist neu?'))),
    check(tr('Einmal am Tag auf GitHub nach neuen Versionen suchen'), {on: !state.config.skip_firmware_check}, 'on', null, async (on) => {
      try {
        await api('PUT', 'config', {...state.config, skip_firmware_check: !on});
        if (draft) draft.skip_firmware_check = !on;
        await refresh();
      } catch (e) {
        notice(tr('Fehler: ') + e.message);
      }
    }),
    el('div', {className: 'row'}, el('button', {onclick: (e) => espAction(e.target, tr('GitHub wird gefragt …'), async () => {
      await api('POST', 'gateway/firmware/check');
    })}, tr('Jetzt suchen'))));
}

function firmwarePart(paired) {
  const f = state.firmware, now = (state.gateway || {}).fw;
  const running = state.gateway_job.running;
  return [el('h3', {}, tr('Firmware')),
    el('p', {}, (now ? tr`Im ESP32 läuft ${now}. ` : '') + (f.newer ? tr`Neu verfügbar: ${f.latest}.` : f.error ? srv(f.error) + '.'
      : f.latest ? tr`Auf GitHub gibt es ${f.latest}${f.latest === now ? tr(', also dieselbe') : ''}.` : f.checked ? tr('Im neuesten Release liegt keine Firmware.') : '')),
    el('div', {className: 'row'},
      paired && f.newer ? el('button', {className: 'main', disabled: running, onclick: (e) => espAction(e.target, '', async () => { await api('POST', 'gateway/firmware/install'); })}, tr`Firmware ${f.latest} einspielen`) : null,
      paired ? el('label', {}, tr('oder Datei von Hand'), el('input', {type: 'file', accept: '.bin', disabled: running, onchange: (e) => {
        const file = e.target.files[0], mine = esp;
        mine.file = null;
        if (file) espAction(e.target, tr('Datei wird geprüft …'), async () => {
          try {
            mine.file = {data: file, version: (await api('POST', 'gateway/firmware/inspect', file)).version};
          } finally {
            render(true); // leert die Auswahl, sonst liesse sich dieselbe Datei nicht noch einmal waehlen
          }
        });
      }})) : null),
    paired && esp.file ? el('div', {className: 'found'},
      el('p', {}, (esp.file.version === now ? tr`Firmware ${esp.file.version} noch einmal einspielen?` : tr`Firmware ${esp.file.version} einspielen?`) + ' '
        + (esp.file.version === now ? tr('Genau diese Version läuft schon.') : now ? tr`Jetzt läuft ${now}.` : '')),
      el('p', {className: 'muted'}, tr('Datei: ') + esp.file.data.name),
      el('div', {className: 'row'},
        el('button', {className: 'main', disabled: running, onclick: (e) => espAction(e.target, tr('Datei wird gelesen …'), async () => {
          const {data} = esp.file;
          esp.file = null;
          await api('POST', 'gateway/firmware/upload', data);
        })}, tr('Ja, einspielen')),
        el('button', {onclick: () => { esp.file = null; render(true); }}, tr('Abbrechen')))) : null,
    paired ? el('p', {className: 'muted'}, tr('Eingespielt wird nur auf Knopfdruck. Läuft die neue Firmware nicht richtig an, nimmt der ESP32 wieder die alte.'))
      : f.newer ? el('p', {className: 'muted'}, tr('Zum Einspielen von hier aus zuerst fest verbinden.')) : null];
}

function pairedPart() {
  if (!esp.settings && !esp.loading && !esp.error) loadEsp();
  const running = state.gateway_job.running, lost = !!state.gateway_error;
  const hello = (state.gateway || {}).hello;
  const form = (work, ...children) => el('form', {onsubmit: (e) => { e.preventDefault(); work(e.target.querySelector('button')); }}, children);
  return [
    el('p', {}, el('strong', {}, esp.name ? tr`Fest verbunden mit ${esp.name}` : tr('Fest verbunden')), '. ',
      hello === 'ok' ? tr('Bekommt der ESP32 eine neue IP-Adresse, meldet er sich von selbst.')
        : hello === 'failed' ? tr('Der ESP32 erreicht dieses Programm nicht von sich aus. Bekommt er eine neue IP-Adresse, trag sie bitte hier ein.') : ''),
    esp.release ? el('div', {className: 'found'},
      el('p', {}, tr('Verbindung wirklich lösen? Die Webseite des ESP32 ist danach wieder offen, und jeder im Heimnetz kann seine Datenports benutzen.')),
      lost ? el('p', {className: 'muted'}, tr('Der ESP32 ist gerade nicht erreichbar. „Nur hier vergessen“ löscht den Schlüssel im Programm, der ESP32 bleibt gesperrt und muss am Gerät gelöst werden: Taster BOOT (IO0) im Betrieb 10 Sekunden halten und loslassen, oder fünfmal hintereinander den Strom für etwa 4 Sekunden einschalten.')) : null,
      el('div', {className: 'row'}, [false, lost ? true : null].filter((v) => v !== null).map((force) =>
        el('button', {disabled: running, onclick: (e) => espAction(e.target, tr('Wird gelöst …'), async () => {
          await api('POST', 'gateway/unpair', {force});
          esp = null;
          return force ? tr('Schlüssel vergessen.') : tr('Verbindung gelöst.');
        })}, force ? tr('Nur hier vergessen') : tr('Ja, lösen'))),
      el('button', {onclick: () => { esp.release = false; render(true); }}, tr('Abbrechen'))))
      : el('div', {className: 'row'}, el('button', {disabled: running, onclick: () => { esp.release = true; render(true); }}, tr('Verbindung lösen')),
        lost ? el('button', {disabled: running, onclick: (e) => probe(e.target)}, tr('Neu verbinden')) : null),
    esp.found ? foundPart() : null,
    esp.settings ? [
      form((button) => espAction(button, '', async () => {
        await api('PUT', 'gateway/wifi', esp.wifi);
        esp.wifi.password = '';
      }), el('h3', {}, tr('WLAN des ESP32')),
      el('div', {className: 'row'}, field(tr('WLAN-Name'), esp.wifi, 'ssid', {maxLength: 32, required: true}),
        field(tr('WLAN-Passwort'), esp.wifi, 'password', {type: 'password', autocomplete: 'new-password', maxLength: 63}),
        el('button', {type: 'submit', disabled: running}, tr('WLAN wechseln'))),
      el('p', {className: 'muted'}, tr('Der ESP32 probiert das neue WLAN erst aus. Klappt es nicht, benutzt er nach spätestens vier Minuten wieder das alte.'))),
      form((button) => espAction(button, tr('Wird gespeichert …'), async () => {
        await api('PUT', 'gateway/settings', esp.settings);
        return tr('Gespeichert. Der ESP32 startet kurz neu.');
      }), el('h3', {}, tr('RS485-Anschluss des ESP32')),
      noPins() ? el('p', {className: 'alert'}, tr('Die Pins sind noch nicht eingestellt. So lange ist der Anschluss aus und das BMS wird nicht gelesen.')) : null,
      el('p', {className: 'muted'}, tr('Die Pins hängen von der Platine und der Verdrahtung ab. Bei der Platine ESP32_Relay X1 passen RX 35 und TX 33. An GPIO16 hängt dort das Relais.')),
      el('div', {className: 'row'}, field(tr('RX-Pin (GPIO)'), esp.settings, 'rx', {type: 'number', min: 0, max: 39, required: true}),
        field(tr('TX-Pin (GPIO)'), esp.settings, 'tx', {type: 'number', min: 0, max: 39, required: true}),
        field(tr('Baud'), esp.settings, 'baud', {type: 'number', min: 1200, max: 115200}),
        field(tr('Name im Netz'), esp.settings, 'host', {maxLength: 31, pattern: '[A-Za-z0-9\\-]+', required: true}),
        el('button', {type: 'submit', disabled: running}, tr('Speichern')))),
    ] : esp.error ? el('p', {}, tr('Einstellungen des ESP32 nicht gelesen: ') + esp.error + ' ',
      el('button', {onclick: () => { esp.error = ''; render(true); }}, tr('Noch einmal'))) : el('p', {className: 'muted'}, tr('Einstellungen des ESP32 werden gelesen …'))];
}

const probe = (button) => action(button, tr('ESP32 wird gesucht …'), async () => {
  esp.found = null;
  esp.password = '';
  try {
    esp.found = await api('POST', 'gateway/probe', {gateway: draft.gateway});
  } finally {
    render(true);
  }
});

function gatewayPart() {
  if (!esp) esp = {found: null, password: '', wifi: {ssid: '', password: ''}, settings: null, error: '', loading: false, release: false};
  const paired = state.config.gateway_paired;
  const save = () => el('button', {className: paired ? 'main' : '', onclick: (e) => action(e.target, tr('Wird gespeichert …'), saveDraft)}, tr('Speichern'));
  return el('section', {className: 'card'}, el('h2', {}, tr('1. Gateway (ESP32)')),
    el('div', {className: 'row'}, field(tr('IP-Adresse'), draft, 'gateway', {placeholder: '192.168.1.50'}),
      paired ? save() : el('button', {className: 'main', onclick: (e) => probe(e.target)}, tr('Verbinden'))),
    el('p', {id: 'gateway-status', role: 'status'}),
    el('p', {id: 'gateway-job', role: 'status'}),
    paired ? pairedPart() : esp.found ? foundPart() : null,
    paired ? null : el('details', {}, el('summary', {}, tr('Ohne feste Verbindung benutzen')),
      el('p', {className: 'muted'}, tr('Für ältere Firmware oder einen Schlüssel, der auf der Webseite des ESP32 von Hand eingetragen wurde.')),
      el('div', {className: 'row'}, secret(tr('Schlüssel (falls eingerichtet)'), draft, 'gateway_key'), save())),
    state.config.gateway ? firmwarePart(paired) : null);
}

function viewSetup() {
  if (state.access.level < 2) return viewLogin(tr('Zum Konfigurieren ist ein Passwort nötig.'));
  if (!draft) draft = structuredClone(state.config);
  const known = [...new Set([...state.packs.map((p) => p.address), ...draft.addresses.filter((a) => a !== 255),
    ...((found.bms && found.bms.packs) || [])])].sort((a, b) => a - b);
  for (const a of known) if (!draft.pack_names.some((p) => p.address === a)) draft.pack_names.push({address: a, name: ''});
  draft.pack_names.sort((a, b) => a.address - b.address);

  const gateway = gatewayPart();

  const current = driverInfo(draft.driver);
  if (searchFor === null) searchFor = current && !current.auto ? current.id : '';
  const wanted = driverInfo(searchFor);
  const auto = state.drivers.filter((d) => d.auto);
  const bmsPart = el('section', {className: 'card'}, el('h2', {}, tr('2. BMS am RS485')),
    el('p', {}, draft.driver
      ? tr`Protokoll ${srv(current.name)}${current.tested ? '' : tr(' (ungetestet)')}, abgefragte Adressen: ${draft.addresses.map((a) => a === 255 ? tr('alle gemeinsam') : a).join(', ')}`
      : tr('Noch kein BMS eingerichtet.')),
    el('div', {className: 'row'}, el('label', {}, tr('BMS-Typ'), el('select', {id: 'bms-type', onchange: (e) => { searchFor = e.target.value; render(true); }},
      el('option', {value: '', selected: !wanted}, tr('Automatisch suchen (probiert RN150 und PACE PC200)')),
      state.drivers.map((d) => el('option', {value: d.id, selected: d.id === searchFor}, srv(d.name) + (d.tested ? '' : tr(' (ungetestet)'))))))),
    el('p', {className: 'muted'}, tr`Der ESP32 muss dafür auf ${(wanted || auto[0]).baud} Baud stehen (${state.config.gateway_paired ? tr('oben unter „RS485-Anschluss des ESP32“') : tr('Webseite des ESP32, „Einstellungen und Update“')}).`,
      wanted && wanted.id === 'pylontech' ? tr(' Steht am Hauptakku der erste kleine Schalter (DIP 1) oben, sind es 9600 Baud. Angeschlossen wird an „RS485“, nicht an „Console“.') : '',
      wanted && wanted.id === 'pylontech-console' ? tr(' „Console“ ist RS232: Statt des RS485-Wandlers gehört ein RS232-Wandler (MAX3232) an den ESP32. Angeschlossen wird am Hauptakku. Die Belegung steht in der Anleitung.') : '',
      wanted && !wanted.tested ? tr(' Dieses Protokoll ist nur mit Beispieldaten geprüft, noch nicht an einem echten BMS. Es liest nur und verstellt nichts.') : ''),
    el('div', {className: 'row'}, el('button', {className: 'main', disabled: !state.config.gateway, onclick: (e) =>
      action(e.target, tr('BMS wird gesucht. Das kann eine Minute dauern.'), async () => {
        found.bms = await api('POST', 'find-bms' + (searchFor ? '?driver=' + encodeURIComponent(searchFor) : ''));
        draft.driver = found.bms.driver;
        draft.addresses = found.bms.addresses;
        await saveDraft();
        return tr`Gefunden: ${found.bms.packs.length} Akku(s) mit ${srv(found.bms.name)}.`;
      })}, tr('BMS suchen')),
      el('button', {onclick: (e) => action(e.target, '', async () => {
        await api('POST', state.paused ? 'resume' : 'pause');
        await refresh();
        render(true);
        return state.paused ? tr('RS485 ist frei. Jetzt kann ein anderes Programm über das Gateway zugreifen.') : tr('Abfrage läuft wieder.');
      })}, state.paused ? tr('Abfrage fortsetzen') : tr('Abfrage pausieren'))),
    sniffPart(),
    draft.pack_names.length ? el('div', {className: 'row'}, draft.pack_names.map((p) =>
      field(tr`Name für Adresse ${p.address}`, p, 'name', {placeholder: tr`Akku ${p.address}`, maxLength: 40}))) : null);

  const packOptions = (b) => el('select', {onchange: (e) => { b.pack = e.target.value === '' ? null : Number(e.target.value); }},
    el('option', {value: ''}, tr('keiner')),
    known.map((a) => el('option', {value: a, selected: b.pack === a}, packName(a))));
  const neeyPart = el('section', {className: 'card'}, el('h2', {}, tr('3. Neey-Balancer')),
    el('p', {className: 'muted'}, tr('Die Handy-App muss geschlossen sein, sonst ist der Balancer belegt.')),
    el('div', {className: 'row'}, el('button', {className: 'main', disabled: !state.config.gateway, onclick: (e) =>
      action(e.target, tr('Bluetooth-Geräte werden gesucht …'), async () => {
        found.neey = await api('POST', 'find-neey');
        found.neey.sort((a, b) => b.rssi - a.rssi);
        render(true);
        return tr`${found.neey.length} Bluetooth-Geräte gefunden.`;
      })}, tr('Balancer suchen'))),
    found.neey ? el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, [tr('Name'), tr('Adresse'), tr('Empfang'), ''].map((h) => el('th', {}, h)))),
      el('tbody', {}, found.neey.map((d) => el('tr', {}, el('td', {}, d.name || tr('ohne Namen')), el('td', {}, d.mac), el('td', {}, d.rssi + ' dBm'),
        el('td', {}, el('button', {disabled: draft.balancers.some((b) => b.mac === d.mac), onclick: () => {
          draft.balancers.push({mac: d.mac, type: d.type, name: '', pack: null});
          render(true);
        }}, tr('Übernehmen')))))))) : null,
    draft.balancers.map((b, i) => el('div', {className: 'row'},
      field(b.mac, b, 'name', {placeholder: tr('Name'), maxLength: 40}),
      el('label', {}, tr('gehört zu'), packOptions(b)),
      el('button', {onclick: () => { draft.balancers.splice(i, 1); render(true); }}, tr('Entfernen')))));

  const timing = el('section', {className: 'card'}, el('h2', {}, tr('4. Abfrage')),
    el('div', {className: 'row'},
      field(tr('BMS alle (s)'), draft, 'bms_seconds', {type: 'number', min: 1, max: 3600}),
      field(tr('Neey alle (s)'), draft, 'neey_seconds', {type: 'number', min: 5, max: 3600}),
      field(tr('RS485-Wartezeit (ms)'), draft, 'rs485_timeout', {type: 'number', min: 100, max: 10000})),
    el('div', {className: 'row'},
      el('button', {className: 'main', onclick: (e) => action(e.target, tr('Wird gespeichert …'), saveDraft)}, tr('Alles speichern'))));
  return [el('div', {className: 'setup'}, versionPart(), gateway, bmsPart, neeyPart, timing, influxPart(), mqttPart(), accessPart())];
}

// ------------------------------------------------------------------- Protokoll

// Aufzeichnung für die Fehlersuche: alles, was über RS485 und Bluetooth geht.
function debugPart() {
  const d = events.debug;
  const text = (label, key, rows, placeholder) => el('label', {className: 'full'}, label,
    el('textarea', {value: debug[key], rows, placeholder, oninput: (e) => { debug[key] = e.target.value; }}));
  const time = (t) => new Date(t).toLocaleString(locale());
  const change = (path, done) => (e) => action(e.target, '', async () => {
    await api('POST', path());
    await refresh();
    render(true);
    return done;
  });
  return el('section', {className: 'card'}, el('h2', {}, tr('Debug-Aufzeichnung')),
    el('p', {}, tr('Zeigt ein BMS oder Balancer falsche Werte oder antwortet es nicht? Die Aufzeichnung hält alle Nachrichten und die daraus gelesenen Werte fest, auch wenn kein Fehler gemeldet wird. Damit lässt sich das Programm für Geräte verbessern, die der Entwickler nicht selbst hat.')),
    d.active
      ? [el('p', {role: 'status'}, tr`Läuft bis ${time(d.until)}, bisher ${d.lines} Einträge. Jetzt am besten „BMS suchen“ oder die Seite öffnen, auf der etwas nicht stimmt.`),
        el('div', {className: 'row'}, el('button', {onclick: change(() => 'debug/stop', tr('Aufzeichnung beendet.'))}, tr('Aufzeichnung beenden')))]
      : [d.started ? el('p', {role: 'status'}, tr`Letzte Aufzeichnung: ${time(d.started)} bis ${time(d.until)}, ${d.lines} Einträge.`) : null,
        state.access.level < 2 ? el('p', {className: 'muted'}, tr('Zum Starten bitte unter „Einrichten“ anmelden.'))
          : el('div', {className: 'row'}, el('label', {}, tr('Dauer'), el('select', {onchange: (e) => { debug.minutes = e.target.value; }},
            [['15', tr('15 Minuten')], ['60', tr('1 Stunde')], ['1440', tr('24 Stunden')]].map(([value, name]) =>
              el('option', {value, selected: value === debug.minutes}, name)))),
          el('button', {className: d.started ? '' : 'main', onclick: change(() => 'debug/start?minutes=' + debug.minutes, tr('Aufzeichnung läuft.'))}, d.started ? tr('Neu aufzeichnen (ersetzt die letzte)') : tr('Aufzeichnung starten')))],
    d.started ? [text(tr('BMS oder Balancer: genaue Bezeichnung und Version'), 'device', 1, tr('z. B. JK-B2A24S20P, Hardware 10.X')),
      text(tr('Was stimmt nicht?'), 'problem', 3, tr('z. B. Der Strom wird zehnmal zu klein angezeigt.')),
      text(tr('Richtige Werte laut App oder Display, zur selben Zeit'), 'values', 3, tr('z. B. 14:05 Uhr: 53,2 V, -12,4 A, 81 %, Zelle 1 3,325 V')),
      el('div', {className: 'row'}, el('button', {className: 'main', onclick: (e) => action(e.target, tr('Datei wird erstellt …'), async () => {
        const {text: log} = await api('GET', 'debug');
        const head = [tr('Gerät: ') + debug.device, tr('Fehler: ') + debug.problem, tr('Richtige Werte: ') + debug.values].join('\n');
        const url = URL.createObjectURL(new Blob([head + '\n\n' + log], {type: 'text/plain'}));
        el('a', {href: url, download: 'bms-debug.txt'}).click();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
        return tr('Datei gespeichert. Sieh sie bitte kurz durch, bevor du sie weitergibst.');
      })}, tr('Debug-Datei speichern')),
      el('a', {href: 'https://github.com/SvenPausH/BMS-Balancer-LAC/issues/new', target: '_blank', rel: 'noopener'}, tr('Auf GitHub melden und Datei anhängen')))] : null,
    el('p', {className: 'muted'}, tr('Passwörter, erkannte Seriennummern, Bluetooth- und IP-Adressen werden aus der Datei entfernt. Die Aufzeichnung liegt nur im Arbeitsspeicher und ist nach einem Neustart des Programms weg.')));
}

function viewLog() {
  if (!events) return [el('p', {className: 'muted'}, tr('Protokoll wird geladen …'))];
  const s = events.stats;
  const total = s.clean + s.mixed + s.disturbed + s.silent;
  const share = (n) => total ? `${n} (${num(n / total * 100, 1)} %)` : String(n);
  return [el('div', {className: 'setup'}, debugPart(), el('section', {className: 'card'}, el('h2', {}, tr('Protokoll')),
    el('p', {}, tr('Hält alle Fehler und Störungen mit den empfangenen Rohdaten fest. Zum Weitergeben als Datei speichern. Dabei werden Seriennummern, Bluetooth- und IP-Adressen entfernt.')),
    el('div', {className: 'row'}, el('a', {className: 'button', href: 'api/log'}, tr('Protokoll speichern'))),
    el('h3', {}, tr`RS485 seit ${new Date(s.since).toLocaleString(locale())}`),
    el('dl', {},
      row(tr('Antwort ohne Störung'), share(s.clean)),
      row(tr('Antwort trotz anderer Daten'), share(s.mixed)),
      row(tr('Gestört, keine Antwort'), share(s.disturbed)),
      row(tr('Nichts empfangen'), share(s.silent)),
      row(tr('Fremde Nachrichten'), String(s.foreign)),
      row(tr('Anfragen mit unlesbaren Bytes'), String(s.garbled))),
    el('p', {className: 'muted'}, tr('Gezählt wird jeder Versuch. Nach einer Störung fragt das Programm noch einmal nach. Fremde Nachrichten kommen von den Akkus: Der Hauptakku fragt die anderen selbst ab. Diese Werte liest das Programm mit und fragt dann nicht noch einmal.')),
    el('h3', {}, tr('Letzte Ereignisse, neueste zuerst')),
    el('div', {className: 'log'}, events.lines.length ? events.lines.slice().reverse().map((l) => el('div', {}, srv(l))) : tr('Noch keine.'))))];
}

// ---------------------------------------------------------------------- Rahmen

function gatewayText() {
  if (!state.config.gateway) return tr('Gateway nicht eingerichtet');
  if (state.gateway_error) return srv(state.gateway_error);
  if (!state.gateway) return tr('ESP32 wird verbunden …');
  const g = state.gateway;
  return tr`ESP32 verbunden, Firmware ${g.fw}, läuft seit ${Math.floor(g.uptime / 3600)} h ${Math.floor(g.uptime / 60) % 60} min, WLAN ${g.rssi} dBm` + (state.firmware.newer ? tr`, neue Firmware ${state.firmware.latest} verfügbar` : '');
}

const views = {'#akkus': viewPacks, '#einstellungen': viewSettings, '#verlauf': viewHistory, '#neey': viewNeey, '#einrichten': viewSetup, '#protokoll': viewLog};

// Nur Akkus und Protokoll zeichnen sich laufend neu, sonst gingen Eingaben verloren.
function render(force) {
  if (loginNeeded) {
    if (force) {
      $('program').textContent = $('gateway').textContent = $('footer').textContent = '';
      $('main').replaceChildren(...viewLogin(tr('Zum Ansehen ist ein Passwort nötig.')));
    }
    return;
  }
  if (!state) return;
  $('logout').hidden = !(state.access.level === 2 ? state.access.config || state.access.view : state.access.view);
  const page = views[location.hash] ? location.hash : '#akkus';
  document.querySelectorAll('nav a').forEach((a) =>
    a.hash === page ? a.setAttribute('aria-current', 'page') : a.removeAttribute('aria-current'));
  $('program').textContent = (state.demo ? tr('Demo mit simulierten Geräten · ') : '') + tr`Go-Programm ${state.version}`
    + (state.firmware.program_newer ? tr`, neue Version ${state.firmware.program} verfügbar` : '') + ' ·';
  $('gateway').textContent = gatewayText();
  $('gateway').className = state.gateway_error ? 'bad' : '';
  $('footer').textContent = tr`Version ${state.version}. BMS und Neey-Balancer verändert das Programm nur, wenn du es ausdrücklich bestätigst.`;
  if (state.busy && running) notice(srv(state.busy) + ' …');
  // Beim Tippen oder Auswählen auf der Protokollseite nichts unter den Fingern austauschen.
  const typing = page === '#protokoll' && document.activeElement && document.activeElement.matches('main textarea, main select');
  if (page === '#akkus' || page === '#protokoll' && !typing || force) $('main').replaceChildren(...views[page]());
  const status = $('gateway-status');
  if (status) {
    status.textContent = gatewayText();
    status.className = state.gateway_error ? 'bad' : 'muted';
  }
  const job = state.gateway_job;
  if ($('gateway-job')) {
    const text = srv(job.text);
    $('gateway-job').textContent = text.charAt(0).toUpperCase() + text.slice(1);
    $('gateway-job').className = job.failed ? 'bad' : job.running ? '' : 'muted';
    if (render.job && !job.running && !force) { // Knöpfe wieder freigeben
      render.job = false;
      esp.settings = null;
      return render(true);
    }
  }
  render.job = job.running;
  versionStatus();
  freeStatus();
  // Diese Seiten brauchen einen Akku, der sich nach dem Start erst melden muss.
  if (['#einstellungen', '#verlauf'].includes(page) && render.empty && state.packs.length && !force) {
    render.empty = false;
    return render(true);
  }
  render.empty = !state.packs.length;
  historyStatus();
  if (page === '#einstellungen' && settings && settings.waiting && !settings.loading) loadSettings(settings.address);
  if ($('sniff-status')) [$('sniff-status').textContent, $('sniff-status').className] = sniffText(state.sniff);
  for (const id of ['influx', 'mqtt']) {
    const e = $(id + '-status');
    if (e) [e.textContent, e.className] = outputText(state.config[id], state[id]);
  }
}

async function refresh() {
  const before = state && state.config.gateway;
  state = await api('GET', 'state');
  // Hat sich der ESP32 unter einer neuen Adresse gemeldet, gilt sie auch im Formular.
  if (draft && draft.gateway === before) draft.gateway = state.config.gateway;
  events = location.hash === '#protokoll' ? await api('GET', 'events') : null;
}

async function tick() {
  if (loginNeeded) {
    setTimeout(tick, 1000);
    return;
  }
  try {
    await refresh();
    render(false);
  } catch (e) {
    if (loginNeeded) {
      setTimeout(tick, 1000);
      return;
    }
    notice(tr('Das Programm antwortet nicht. Läuft es noch?'));
    tick.failed = true;
    setTimeout(tick, 3000);
    return;
  }
  if (tick.failed) {
    tick.failed = false;
    notice('');
  }
  setTimeout(tick, 2000);
}

$('logout').addEventListener('click', (e) => action(e.target, '', async () => {
  await api('POST', 'logout');
  draft = access = neey = searchFor = esp = null;
  await refresh().catch(() => {});
  render(true);
}));
// Umschalten ohne Neuladen, damit offene Eingaben erhalten bleiben.
$('language').addEventListener('change', async (e) => {
  await setLanguage(e.target.value, true);
  notice('');
  render(true);
});
addEventListener('hashchange', () => {
  draft = access = neey = searchFor = esp = history = settings = null;
  notice('');
  render(true);
  if (location.hash === '#protokoll') refresh().then(() => render(true)).catch(() => {});
});
startLanguage().then(refresh).then(() => render(true)).catch(() => {}).finally(tick);
