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
const num = (v, digits) => v.toLocaleString('de-DE', {minimumFractionDigits: digits, maximumFractionDigits: digits});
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
  if (!r.ok) throw new Error(data.error);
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
    result = 'Fehler: ' + e.message;
  }
  running = false;
  notice(result);
  button.disabled = false;
}

function age(time) {
  const s = Math.max(0, Math.round((new Date(state.now) - new Date(time)) / 1000));
  if (s < 90) return `vor ${s} s`;
  if (s < 5400) return `vor ${Math.round(s / 60)} min`;
  return 'zuletzt ' + new Date(time).toLocaleString('de-DE');
}
const isOld = (time, seconds) => new Date(state.now) - new Date(time) > Math.max(30, seconds * 4) * 1000;

function packName(address) {
  const n = state.config.pack_names.find((p) => p.address === address);
  return n && n.name ? n.name : 'Akku ' + address;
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
    el('thead', {}, el('tr', {}, el('th', {}, 'Zelle'),
      bmsCells.length ? el('th', {className: 'num'}, 'BMS (V)') : null,
      neeyCells ? el('th', {className: 'num'}, 'Neey (V)') : null,
      neeyCells ? el('th', {className: 'num'}, 'Leitung (mΩ)') : null,
      el('th', {}, 'Lage'))),
    el('tbody', {}, rows)));
}

const duration = (s) => s >= 48 * 3600 ? `${Math.floor(s / 86400)} Tage ${Math.floor(s / 3600) % 24} h`
  : `${Math.floor(s / 3600)} h ${Math.floor(s / 60) % 60} min`;

// Zellwerte wie auf der Statusseite der Neey-App.
function neeyVoltages(c) {
  const v = c.voltages.filter((x) => x > 0);
  if (!v.length) return '–';
  const min = Math.min(...v), max = Math.max(...v);
  return `${num(min, 3)} bis ${num(max, 3)}\u00a0V, Mittel ${num(v.reduce((a, b) => a + b) / v.length, 3)}\u00a0V, Differenz ${num((max - min) * 1000, 0)}\u00a0mV`;
}

function balancerPart(b) {
  const ref = state.config.balancers.find((r) => r.mac === b.mac);
  const parts = [el('h3', {}, 'Neey ' + (ref.name || b.mac))];
  if (b.error) parts.push(el('p', {className: 'alert'}, 'Balancer: ' + b.error));
  if (b.cells) {
    const c = b.cells, s = b.settings;
    if (c.errors) parts.push(el('p', {className: 'alert'}, c.errors.join(', ')));
    parts.push(el('dl', {className: isOld(b.updated, state.config.neey_seconds) ? 'stale' : ''},
      row('Zustand', c.status),
      row('Alarme', c.errors ? c.errors.length + ' (siehe oben)' : 'keine (Zellen, Messleitungen, Temperaturen normal)'),
      row('Gesamtspannung', num(c.total, 2) + ' V'),
      row('Zellen', neeyVoltages(c)),
      row('Ausgleichsstrom', num(c.current, 2) + ' A'),
      row('Temperatur', c.temps.map((t) => num(t, 1)).join(' / ') + ' °C'),
      s && row('Ausgleich (Equalizing)', s.enabled ? 'eingeschaltet' : 'ausgeschaltet'),
      s && row('Zellen (Qty)', String(s.cell_count)),
      s && row('Startdifferenz (Startup DifVol)', num(s.trigger_v, 3) + ' V'),
      s && row('Max. Strom (Max EquCur)', num(s.max_current_a, 3) + ' A'),
      s && row('Stopp unter (StopVol)', num(s.sleep_v, 3) + ' V'),
      s && row('Start ab (RunVol)', num(s.start_v, 3) + ' V'),
      s && row('Kapazität (Soc)', num(s.capacity_ah, 0) + ' Ah'),
      s && row('Akkutyp (BatType)', s.battery_type),
      s && row('Summer (Buzzer)', s.buzzer),
      b.info && row('Gerät', `${b.info.model}, ${b.info.hardware}, ${b.info.software}`),
      c.uptime_s !== null && row('Läuft seit (RunTime)', duration(c.uptime_s)),
      b.info && row('Betriebszeit gesamt', `${duration(b.info.runtime_s)}, ${b.info.power_ons} Mal eingeschaltet`),
      b.info && b.info.date && row('Hergestellt', b.info.date.replace(/^(\d{4})(\d\d)(\d\d)$/, '$3.$2.$1')),
      b.link && row('Bluetooth', b.link === 'on' ? 'dauerhaft verbunden' : state.neey_free ? 'freigegeben' : 'wird neu verbunden'),
      row('Gelesen', age(b.updated))));
  } else if (!b.error) {
    parts.push(el('p', {className: 'muted'}, 'Wird gelesen …'));
  }
  return parts;
}

const driverInfo = (id) => state.drivers.find((d) => d.id === id);

// Manche BMS nennen nur einen Teil der Kapazitätswerte; 0 heißt unbekannt.
function capacity(p) {
  const full = p.full_ah > 0 ? ` von ${num(p.full_ah, 1)}` : '';
  const design = p.design_ah > 0 ? ` (Nennwert ${num(p.design_ah, 0)} Ah)` : '';
  return full || p.remaining_ah > 0 ? `${num(p.remaining_ah, 1)}${full} Ah${design}` : '–';
}

// Fasst "Zellen 1", "Zellen 2" ... zu einer Zeile zusammen.
function temperatures(temps) {
  const groups = new Map();
  for (const t of temps) {
    const name = t.name.replace(/ \d+$/, '');
    groups.set(name, [...(groups.get(name) || []), num(t.value, 1)]);
  }
  return [...groups].map(([name, values]) => el('div', {}, `${name} ${values.join(' / ')} °C`));
}

function packCard(p) {
  const balancers = state.balancers.filter((b) =>
    state.config.balancers.find((r) => r.mac === b.mac).pack === p.address);
  const neey = balancers.find((b) => b.cells);
  const old = isOld(p.updated, state.config.bms_seconds);
  const cells = p.cells.filter((v) => v > 0);
  const spread = cells.length ? (Math.max(...cells) - Math.min(...cells)) * 1000 : 0;
  const onoff = (v) => v === null ? '–' : v ? 'ein' : 'aus';
  return el('section', {className: 'card'},
    el('div', {className: 'top'}, el('h2', {}, packName(p.address)),
      el('span', {className: old ? 'bad' : 'muted'}, (old ? 'veraltet, ' : p.overheard ? 'mitgelesen ' : '') + age(p.updated))),
    el('div', {className: old ? 'stale' : ''},
      el('div', {className: 'big'},
        el('div', {}, el('strong', {}, num(p.soc, 0) + ' %'), ' ', el('span', {}, 'Ladestand')),
        el('div', {}, el('strong', {}, num(p.voltage, 2) + ' V')),
        el('div', {}, el('strong', {}, num(p.current, 2) + ' A'), ' ',
          el('span', {}, p.current < 0 ? 'Entladen' : p.current > 0 ? 'Laden' : '')),
        el('div', {}, el('strong', {}, num(spread, 0) + ' mV'), ' ', el('span', {}, 'Zellunterschied'))),
      p.protections && el('p', {className: 'alert'}, 'Schutz aktiv: ' + p.protections.join(', ')),
      p.warnings && el('p', {className: 'alert'}, 'Warnung: ' + p.warnings.join(', ')),
      el('dl', {},
        row('Kapazität', capacity(p)),
        p.soh !== null && row('Zustand (SOH)', num(p.soh, 0) + ' %'),
        row('Zyklen', String(p.cycles)),
        row('Laden / Entladen', onoff(p.charge_mos) + ' / ' + onoff(p.discharge_mos)),
        p.balancer_active !== undefined && row('Ausgleich im BMS', p.balancer_active ? 'läuft' : 'ruht'),
        p.max_charge_a !== null && row('Erlaubter Strom', `Laden ${num(p.max_charge_a, 0)} A, Entladen ${num(p.max_discharge_a, 0)} A`),
        p.temps && row('Temperaturen', temperatures(p.temps)))),
    cellTable(p.cells, neey ? neey.cells : null, p.balancing || []),
    balancers.map(balancerPart));
}

// Ab Firmware 0.3.1 bleibt RS485 aus, bis jemand die Pins einträgt.
const noPins = () => state.gateway && state.gateway.rs485 === '0';

function viewPacks() {
  if (!state.config.gateway) {
    return [el('div', {className: 'card'}, el('h2', {}, 'Noch nicht eingerichtet'),
      el('p', {}, 'Trage zuerst die IP-Adresse des ESP32 ein und suche dann nach BMS und Balancern.'),
      el('p', {}, el('a', {href: '#einrichten'}, 'Zur Einrichtung')))];
  }
  const errors = Object.entries(state.bms_errors).map(([a, text]) =>
    el('p', {className: 'alert'}, `BMS-Adresse ${a}: ${text}`));
  const driver = driverInfo(state.config.driver);
  if (driver && !driver.tested && state.packs.length) {
    errors.push(el('p', {className: 'alert'}, `${driver.name} ist noch an keinem echten BMS getestet. Bitte vergleiche die Werte mit der App oder Software des Herstellers.`));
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
    errors.push(el('p', {className: 'muted'}, state.config.driver ? 'Warte auf Messwerte …' : 'Noch kein BMS eingerichtet.'));
  }
  return [noPins() ? el('p', {className: 'alert'}, 'Am ESP32 sind die RS485-Pins noch nicht eingestellt, deshalb wird kein BMS gelesen. ',
    state.config.gateway_paired ? el('a', {href: '#einrichten'}, 'Unter „Einrichten“ eintragen') : 'Trage sie auf der Webseite des ESP32 unter „Einstellungen und Update“ ein.') : null,
    state.neey_free ? el('p', {className: 'alert'}, `Bluetooth ist für die Handy-App freigegeben, noch ${minutesLeft()}. So lange kommen von den Balancern keine neuen Werte, und jeder in Reichweite kann sich mit ihnen verbinden.`) : null,
    state.paused ? el('p', {className: 'alert'}, (state.sniff.active ? 'Das Programm hört am RS485 nur mit und fragt nicht selbst ab.' : 'Die BMS-Abfrage ist pausiert.') + ' Unter „Einrichten“ kannst du sie fortsetzen.') : null,
    ...recentEvents(), ...errors, el('div', {className: 'packs'}, packs), eventsPart()].filter(Boolean);
}

const eventTime = (e) => new Date(e.time).toLocaleString('de-DE');

// Auffälligkeiten der letzten 24 Stunden stehen oben, alle anderen nur in der Liste.
function recentEvents() {
  const recent = state.events.filter((e) => new Date(state.now) - new Date(e.time) < 24 * 3600e3);
  if (!recent.length) return [];
  const [e] = recent;
  return [el('p', {className: 'alert'}, `${packName(e.address)}, ${eventTime(e)}: ${e.text}.` +
    (recent.length > 1 ? ` Weitere ${recent.length - 1} in den letzten 24 Stunden, siehe unten.` : ''))];
}

function eventsPart() {
  if (!state.events.length) return null;
  return el('section', {className: 'card events'}, el('h2', {}, 'Neustarts und SOC-Sprünge'),
    el('p', {className: 'muted'}, 'Ein Sprung heißt: Der Ladestand hat sich stärker geändert, als der gemessene Strom erklärt. Auch ein Abgleich beim Vollladen oder ein von Hand gesetzter Wert erscheint hier.'),
    el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, ['Zeit', 'Akku', 'Was'].map((h) => el('th', {}, h)))),
      el('tbody', {}, state.events.map((e) => el('tr', {}, el('td', {}, eventTime(e)), el('td', {}, packName(e.address)), el('td', {}, e.text)))))));
}

// ---------------------------------------------------------------- BMS-Verlauf

const historyMessages = (e) => [...e.faults.map((t) => 'Störung: ' + t), ...e.protections.map((t) => 'Schutz: ' + t), ...e.alarms.map((t) => 'Alarm: ' + t)];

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
  if (driver && !driver.history) return [el('div', {className: 'card'}, el('h2', {}, 'Verlauf im BMS'), el('p', {}, `Bei ${driver.name} kann das Programm den Verlauf noch nicht auslesen.`))];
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
      notice('Fehler: ' + e.message);
      render(true);
    }
  };
  const locked = state.access.level < 2;
  const daily = check('Einmal am Tag von selbst lesen, bei allen Akkus', {on: state.config.history_daily}, 'on', null, (on) => save({history_daily: on}));
  daily.querySelector('input').disabled = locked;
  const keep = el('label', {}, 'Gelesene Einträge aufbewahren', el('select', {id: 'history-keep', disabled: locked, onchange: (e) => save({history_months: Number(e.target.value)})},
    [[3, '3 Monate'], [12, '1 Jahr'], [-1, 'für immer']].map(([value, text]) => el('option', {value, selected: state.config.history_months === value}, text))));
  const card = el('section', {className: 'card'}, el('h2', {}, 'Verlauf im BMS'),
    el('p', {}, 'Liest die Einträge, die das BMS selbst gespeichert hat, wie „History records“ in der Gobel-Software. Das verändert nichts im BMS, und die normale Abfrage läuft weiter. Gelesene Einträge merkt sich das Programm, auch wenn das BMS sie längst überschrieben hat.'),
    el('div', {className: 'row'}, el('label', {}, 'Akku', el('select', {disabled: busy, onchange: (e) => historyOf(Number(e.target.value))}, addresses.map((a) =>
      el('option', {value: a, selected: history && history.address === a}, packName(a))))),
    busy ? el('button', {onclick: (e) => action(e.target, '', async () => { await api('POST', 'history/' + state.history.address + '/stop'); })}, 'Abbrechen')
      : el('button', {className: 'main', disabled: !addresses.length, onclick: start(false)}, has ? 'Neue Einträge lesen' : 'Verlauf lesen'),
    !busy && has ? el('button', {onclick: start(true)}, 'Alle neu lesen') : null,
    !busy && has ? el('button', {onclick: (e) => action(e.target, '', saveHistory)}, 'Als CSV speichern') : null),
    el('p', {id: 'history-status', role: 'status'}),
    busy ? el('progress', {id: 'history-progress'}) : null,
    daily, el('p', {className: 'muted'}, 'Sinnvoll, wenn du einem Problem nachgehst: Das BMS behält nur die letzten 500 Einträge, das können wenige Tage sein. Alle Einträge zu lesen dauert einige Minuten, nur die neuen meist Sekunden.'),
    el('div', {className: 'row'}, keep), el('p', {className: 'muted'}, 'Gilt für alle Akkus. Ältere Einträge löscht das Programm beim nächsten Lesen aus seinem Speicher. Was noch im BMS steht, bleibt immer erhalten.'));
  return [el('div', {className: 'setup'}, card), historyTable()].filter(Boolean);
}

function historyTable() {
  if (!history) return null;
  if (history.error) return el('p', {className: 'alert'}, history.error);
  if (!history.data) return null;
  if (history.data.waiting) return el('p', {className: 'muted'}, 'Warte auf eine Antwort dieses Akkus, dann erscheint sein gemerkter Verlauf.');
  if (!history.data.read) return el('p', {className: 'muted'}, 'Der Verlauf dieses Akkus wurde noch nie gelesen.');
  const {data} = history;
  const list = data.entries;
  const count = history.cells ? Math.max(0, ...data.entries.map((e) => (e.cells || []).length)) : 0;
  const n = (v, digits) => el('td', {className: 'num'}, num(v, digits));
  const temps = (t) => (t || []).map((v) => num(v, 0)).join(' / ');
  const head = (text, right) => el('th', {className: right ? 'num' : ''}, text);
  const older = data.matches - list.length;
  return el('section', {className: 'card history'}, el('h2', {}, `${packName(history.address)}, zuletzt gelesen ${new Date(data.read).toLocaleString('de-DE')}`),
    el('p', {className: 'muted'}, `${num(data.total, 0)} Einträge gemerkt, Zeiten laut Uhr im BMS.` + (history.from || history.to ? ` Im gewählten Zeitraum: ${num(data.matches, 0)}${history.only ? ' mit Alarm, Schutz oder Störung' : ''}.` : '')),
    data.gap ? el('p', {className: 'alert'}, (data.missing ? `${data.missing} Einträge ließen sich auch nach mehreren Versuchen nicht lesen.` : 'Das letzte Lesen wurde vorzeitig beendet.') + ' Dazwischen können Einträge fehlen, deshalb liest das Programm beim nächsten Mal alle.') : null,
    data.refused ? el('p', {className: 'muted'}, `${data.refused} Einträge hat das BMS beim letzten Lesen abgelehnt. Die Gründe stehen im Protokoll.`) : null,
    historyRange(),
    check('Nur Einträge mit Alarm, Schutz oder Störung', history, 'only', () => loadHistory({limit: HISTORY_FIRST})),
    check('Alle Zellspannungen zeigen', history, 'cells', () => render(true)),
    list.length ? el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, head('Zeit'), head('Meldungen'), head('Spannung (V)', 1), head('Strom (A)', 1), head('Rest (Ah)', 1), head('Voll (Ah)', 1),
        head('Zelle max. (V)', 1), head('Zelle min. (V)', 1), head('Unterschied (mV)', 1), head('Zellen (°C)'), head('MOSFET (°C)'), head('Umgebung (°C)'),
        Array.from({length: count}, (_, i) => head('Z' + (i + 1), 1)))),
      el('tbody', {}, list.map((e) => el('tr', {}, el('td', {}, historyTime(e)), el('td', {className: historyMessages(e).length ? 'text' : 'muted'}, historyMessages(e).join(', ') || 'keine'),
        n(e.voltage, 2), n(e.current, 2), n(e.remaining_ah, 1), n(e.full_ah, 1), n(e.max_cell, 3), n(e.min_cell, 3), n((e.max_cell - e.min_cell) * 1000, 0),
        el('td', {}, temps(e.cell_temps)), el('td', {}, temps(e.mos_temps)), el('td', {}, temps(e.ambient_temps)),
        Array.from({length: count}, (_, i) => el('td', {className: 'num'}, e.cells && e.cells[i] !== undefined ? num(e.cells[i], 3) : '–')))))))
      : el('p', {}, history.only ? 'In keinem Eintrag steht ein Alarm, ein Schutz oder eine Störung.' : history.from || history.to ? 'In diesem Zeitraum gibt es keine Einträge.' : 'Keine Einträge.'),
    older > 0 ? el('div', {className: 'row'}, el('button', {onclick: (e) => action(e.target, '', () => loadHistory({limit: history.limit + HISTORY_MORE}))}, 'Ältere zeigen'), el('span', {className: 'muted'}, `${num(older, 0)} weitere`)) : null);
}

// Zeitraum fuer Tabelle und CSV-Datei. Erst der Knopf wendet ihn an, sonst
// wuerde die Seite schon waehrend des Tippens neu aufgebaut.
function historyRange() {
  const pick = history.pick = history.pick || {from: history.from, to: history.to};
  const show = (from, to) => notice('') || loadHistory({from, to, pick: null, limit: HISTORY_FIRST});
  return el('form', {className: 'row', onsubmit: (e) => {
    e.preventDefault();
    if (pick.from && pick.to && pick.to < pick.from) return notice('Das Datum „bis“ liegt vor „von“.');
    show(pick.from, pick.to);
  }}, field('Von', pick, 'from', {type: 'date'}), field('Bis', pick, 'to', {type: 'date'}), el('button', {}, 'Zeitraum anzeigen'),
  history.from || history.to ? el('button', {type: 'button', onclick: () => show('', '')}, 'Alle anzeigen') : null,
  el('span', {className: 'muted'}, 'Gilt auch für die CSV-Datei.'));
}

const historyTime = (e) => e.time.replace(/^(\d{4})-(\d\d)-(\d\d)/, '$3.$2.$1');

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
  const added = h.added === 1 ? '1 neuer Eintrag' : `${num(h.added, 0)} neue Einträge`;
  e.textContent = h.running ? (!h.total ? 'Anzahl der Einträge wird abgefragt …' : h.all ? `${packName(h.address)}: ${h.done} von ${h.total} Einträgen gelesen …` : `${packName(h.address)}: ${added} gelesen …`)
    : h.address !== history.address || !h.finished ? '' : h.error ? h.error + (h.added ? ` (${added} gespeichert)` : '') : h.added ? added + ' gespeichert.' : 'Keine neuen Einträge.';
  e.className = h.error ? 'bad' : '';
  if (history.data && history.data.waiting && !history.loading) loadHistory();
}

// Trennzeichen und Komma wie in einer deutschen Tabellenkalkulation.
async function saveHistory() {
  const {entries} = await api('GET', `history/${history.address}?limit=0&from=${history.from}&to=${history.to}`); // alle im Zeitraum, auch die nicht gezeigten
  const most = (key) => entries.reduce((n, e) => Math.max(n, (e[key] || []).length), 0);
  const groups = [['Zelle', 'cells', 'V', 3], ['Zelltemperatur', 'cell_temps', '°C', 1], ['MOSFET', 'mos_temps', '°C', 1], ['Umgebung', 'ambient_temps', '°C', 1]].map((g) => [...g, most(g[1])]);
  const plain = (v, digits) => v === undefined ? '' : v.toFixed(digits).replace('.', ',');
  const lines = [['Zeit (Uhr des BMS)', 'Spannung (V)', 'Strom (A)', 'Restkapazität (Ah)', 'Vollkapazität (Ah)', 'Höchste Zelle (V)', 'Niedrigste Zelle (V)', 'Alarm', 'Schutz', 'Störung',
    ...groups.flatMap(([name, , unit, , count]) => Array.from({length: count}, (_, i) => `${name} ${i + 1} (${unit})`)), 'Rohdaten']];
  for (const e of entries) {
    lines.push([e.time, plain(e.voltage, 3), plain(e.current, 2), plain(e.remaining_ah, 2), plain(e.full_ah, 2), plain(e.max_cell, 3), plain(e.min_cell, 3),
      e.alarms.join(', '), e.protections.join(', '), e.faults.join(', '),
      ...groups.flatMap(([, key, , digits, count]) => Array.from({length: count}, (_, i) => plain((e[key] || [])[i], digits))), e.raw]);
  }
  const url = URL.createObjectURL(new Blob(['\ufeff' + lines.map((l) => l.join(';')).join('\r\n') + '\r\n'], {type: 'text/csv'}));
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
  const box = check(`Ändern bei ${packName(address)} erlauben`, {on: state.bms_write && state.config.bms_write.includes(address)}, 'on', null, (on) => action(box.firstChild, '', async () => {
    try {
      await api('PUT', `bms/${address}/write`, {on});
    } finally {
      await refresh();
      await loadSettings(address);
      render(true);
    }
    return on ? 'Ändern ist jetzt erlaubt. Bitte jetzt „Neu lesen“ anklicken.' : 'Ändern ist wieder gesperrt.';
  }));
  box.firstChild.disabled = !state.bms_write || state.access.level < 2;
  return el('div', {}, box, state.bms_write ? null : el('p', {className: 'muted'},
    'Der Hauptschalter ist aus. Zum Einschalten in der docker-compose.yml unter „environment:“ die Zeile ', el('code', {}, 'BMS_SCHREIBEN: "ja"'),
    ' eintragen und „docker-compose up -d“ ausführen. Ohne Docker das Programm so starten: ', el('code', {}, 'BMS_SCHREIBEN=ja ./bms-balancer')));
}

function viewSettings() {
  const addresses = state.packs.map((p) => p.address);
  if (addresses.length && !settings) loadSettings(addresses[0]);
  const select = el('select', {id: 'address', onchange: (e) => loadSettings(Number(e.target.value))}, addresses.map((a) =>
    el('option', {value: a, selected: settings && settings.address === a}, packName(a))));
  if (settings && settings.edit) return [el('div', {className: 'setup'}, bmsEditor(settings.edit))];
  const has = settings && settings.list;
  const card = el('div', {className: 'card'}, el('h2', {}, 'Einstellungen im BMS'),
    el('p', {}, 'Liest alle beschriebenen Einstellungen und merkt sie sich. Das Lesen verändert nichts. Gruppen, Reihenfolge und Einheiten sind wie in der Gobel-Software.'),
    el('div', {className: 'row'}, el('label', {}, 'Akku', select),
      el('button', {className: 'main', disabled: !addresses.length, onclick: (e) => action(e.target, 'Einstellungen werden gelesen, das dauert bis zu einer halben Minute.', async () => {
        const address = Number(select.value);
        settings = {address, ...await api('POST', 'settings/' + address)};
        render(true);
      })}, has ? 'Neu lesen' : 'Einstellungen lesen'),
      has && el('button', {onclick: saveSettings}, 'Als Datei speichern')),
    has ? el('p', {}, el('strong', {}, 'Stand: ' + new Date(settings.read).toLocaleString('de-DE')),
      settings.stored ? '. Gemerkte Werte. Wurde seitdem etwas am BMS geändert, zum Beispiel mit der Gobel-Software, bitte neu lesen. Auch die Uhr und der Balancing-Zustand sind von damals.' : '') : null);
  if (settings && state.config.driver === 'rn') card.append(bmsWriteCheck(settings.address));
  const result = settings && settings.result ? el('div', {className: 'setup'}, bmsResult(settings.result)) : null;
  if (!has) {
    if (settings) card.append(settings.error ? el('p', {className: 'alert'}, settings.error) : el('p', {className: 'muted'}, settings.waiting ? 'Warte auf eine Antwort dieses Akkus, dann erscheinen seine gemerkten Werte.' : settings.loading ? '' : 'Die Einstellungen dieses Akkus wurden noch nie gelesen.'));
    return [result, card].filter(Boolean);
  }
  // Einen Grund, der für alle Blöcke gilt, nur einmal nennen.
  const locks = new Set(settings.list.filter((s) => s.edits || s.clock || s.locked).map((s) => s.locked || ''));
  const locked = locks.size === 1 ? [...locks][0] : '';
  card.append(el('p', {className: 'muted'}, (locked ? locked + '. ' : '') +
    'Stromgrenzen, Kurzschlussschutz, Akku-Aufbau, Kommunikation, Wechselrichter und Kalibrierung lassen sich hier absichtlich nicht ändern.'));
  return [result, card, state.config.driver === 'rn' && gobelView(settings.list, locked), rawTable(settings.list)].flat(Infinity).filter(Boolean);
}

const shown = (text) => el('dd', {}, text);

// gobelView zeigt die Einstellungen in den Gruppen der Gobel-Software und
// darunter, was es nur hier gibt.
function gobelView(list, locked) {
  const blocks = new Map(list.map((s) => [s.code, s]));
  const used = new Map(); // Code -> gezeigte Felder
  const pages = GOBEL.map((p) => el('section', {className: 'gobel'},
    el('h2', {}, p.page, el('span', {className: 'muted'}, p.name)),
    p.rows.map((groups) => el('div', {className: 'groups' + (groups.length < 4 ? ' few' : '')}, groups.map((g) => {
      const s = blocks.get(g.code);
      if (!s) return null;
      const values = new Map((s.values || []).map((v) => [v.name, v.value]));
      used.set(g.code, new Set(s.error ? [] : g.rows.map((r) => r[1])));
      return el('div', {className: 'card group'}, el('h3', {}, g.title, el('span', {className: 'muted'}, s.name)),
        s.error ? el('p', {className: 'muted'}, s.error)
          : !s.values ? el('p', {className: 'muted'}, 'Unerwarteter Aufbau, siehe Rohdaten unten.')
          : el('dl', {}, g.rows.map(([label, name, text]) => {
            const value = values.get(name);
            if (value === undefined) return [el('dt', {}, label), shown('fehlt')];
            const same = gobelValue(value, label);
            const explain = (text || name) + (same === value ? '' : ', ' + value);
            return [el('dt', {}, label, el('small', {}, explain)), shown(same)];
          })),
        g.note ? el('p', {className: 'muted'}, g.note) : null,
        s.locked && s.locked === locked ? null : bmsChange(s));
    })))));
  // A0, A1 und A3 wiederholen nur Version und Seriennummern von oben.
  const extra = list.filter((s) => !s.code.startsWith('A')).map((s) => {
    const known = used.get(s.code);
    const values = (s.values || []).filter((v) => !known || !known.has(v.name));
    return values.length ? el('div', {className: 'card group'}, el('h3', {}, s.name, el('span', {className: 'muted'}, s.code)),
      el('dl', {}, values.map((v) => [el('dt', {}, v.name), shown(v.value)]))) : null;
  });
  return [pages, el('section', {className: 'gobel'}, el('h2', {}, 'Nur hier', el('span', {className: 'muted'}, 'zeigt die Gobel-Software nicht')),
    el('p', {className: 'muted'}, '„(vermutet)“ heißt: aus Lage und Wert geschlossen, nicht belegt.'),
    el('div', {className: 'groups flow'}, extra))];
}

function rawTable(list) {
  return el('details', {className: 'card'}, el('summary', {}, 'Alle Blöcke mit Rohdaten'),
    el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, ['Code', 'Name', 'Werte', 'Rohdaten'].map((h) => el('th', {}, h)))),
      el('tbody', {}, list.map((s) => el('tr', {},
        el('td', {}, s.code), el('td', {}, s.name),
        el('td', {className: s.error ? 'muted' : ''}, s.error || [(s.values || []).map((v) => el('div', {}, `${v.name}: ${v.value}`)),
          s.note && el('div', {className: 'muted'}, s.note)]),
        el('td', {className: 'raw'}, s.raw)))))));
}

// Knopf zum Ändern eines Blocks oder der Grund, warum es noch nicht geht.
function bmsChange(s) {
  if (s.locked) return el('div', {className: 'muted'}, s.locked);
  if (!s.edits && !s.clock) return null;
  if (state.access.level < 2) return el('div', {className: 'muted'}, 'Zum Ändern bitte unter „Einrichten“ anmelden.');
  return el('button', {onclick: (e) => action(e.target, '', async () => {
    const backups = s.clock ? [] : (await api('GET', `bms/${settings.address}/backups`)).filter((b) => b.code === s.code);
    settings.result = null;
    settings.edit = {block: s, backups, review: !!s.clock, values: Object.fromEntries((s.edits || []).map((f) => [f.name, f.value]))};
    render(true);
    scrollTo(0, 0);
  })}, s.clock ? 'Uhr stellen' : 'Ändern');
}

function bmsResult(r) {
  return el('section', {className: 'card'}, el('h2', {}, 'Ergebnis'), el('p', {className: r.ok ? '' : 'alert'}, r.message),
    (r.items || []).length ? el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, ['Einstellung', 'Vorher', 'Gewünscht', 'Jetzt im BMS'].map((h) => el('th', {}, h)))),
      el('tbody', {}, r.items.map((i) => el('tr', {}, el('td', {}, i.name), el('td', {}, i.old), el('td', {}, i.wanted),
        el('td', {className: i.ok ? '' : 'bad'}, i.actual || 'unbekannt')))))) : null);
}

function bmsEditor(edit) {
  const {block, values} = edit;
  const fields = block.edits || [];
  const changed = fields.filter((f) => Math.abs(values[f.name] - f.value) > 1e-9);
  const back = () => { settings.edit = null; notice(''); render(true); };
  const title = `${block.name}, ${packName(settings.address)}`;
  if (edit.review) {
    const cancel = el('button', {onclick: () => { if (block.clock) back(); else { edit.review = false; render(true); } }}, 'Zurück');
    return el('section', {className: 'card'}, el('h2', {}, block.clock ? 'Uhr stellen' : 'Änderungen prüfen'),
      el('p', {}, block.clock
        ? `Die Uhr im BMS (${title}) wird auf die Zeit dieses Geräts gestellt, jetzt ${new Date().toLocaleTimeString('de-DE', {timeStyle: 'short'})} Uhr. Schutzwerte ändern sich dabei nicht.`
        : `Diese Werte werden in das BMS geschrieben (${title}):`),
      block.clock ? null : el('div', {className: 'wide'}, el('table', {},
        el('thead', {}, el('tr', {}, ['Einstellung', 'Bisher', 'Neu'].map((h) => el('th', {}, h)))),
        el('tbody', {}, changed.map((f) => el('tr', {}, el('td', {}, f.name), el('td', {}, fieldText(f, f.value)),
          el('td', {}, el('strong', {}, fieldText(f, values[f.name])))))))),
      el('p', {className: 'muted'}, 'Das Programm sichert vorher die bisherigen Werte und liest das BMS danach zur Kontrolle neu aus. Das dauert bis zu zwei Minuten. Die Gobel-Software darf dabei nicht verbunden sein.'),
      el('div', {className: 'row'}, el('button', {className: 'main', onclick: (e) => {
        cancel.disabled = true;
        action(e.target, 'Wird geschrieben und zurückgelesen. Bitte warten …', async () => {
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
            throw new Error(result.message + ' Die Einstellungen ließen sich danach nicht neu lesen: ' + err.message);
          } finally {
            render(true);
          }
          return result.ok ? 'Geschrieben und geprüft.' : 'Bitte das Ergebnis ansehen.';
        });
      }}, block.clock ? 'Uhr jetzt stellen' : 'Jetzt in das BMS schreiben'), cancel));
  }
  return [el('form', {className: 'card', onsubmit: (e) => {
    e.preventDefault();
    edit.review = changedNow();
    notice(edit.review ? '' : 'Du hast noch nichts geändert.');
    render(true);
  }}, el('h2', {}, title),
  el('p', {className: 'muted'}, 'Verstelle Schutzwerte nur, wenn du weißt, was deine Zellen vertragen. Die Grenzen hier passen zu LiFePO4.'),
  el('div', {className: 'fields'}, fields.map((f) => el('label', {}, f.name,
    el('input', {type: 'number', min: Math.min(f.min, f.value), max: Math.max(f.max, f.value), step: 'any', required: true,
      value: values[f.name].toFixed(f.digits), oninput: (e) => { values[f.name] = e.target.valueAsNumber; }}),
    el('span', {className: 'muted'}, `${num(f.min, f.digits)} bis ${num(f.max, f.digits)} ${f.unit}`)))),
  el('div', {className: 'row'}, el('button', {className: 'main', type: 'submit'}, 'Änderungen prüfen'),
    el('button', {type: 'button', onclick: back}, 'Abbrechen'))),
  edit.backups.length ? el('section', {className: 'card'}, el('h2', {}, 'Gesicherte frühere Werte'),
    el('p', {className: 'muted'}, 'Vor jedem Schreiben gesichert. „In das Formular laden“ schreibt noch nichts.'),
    edit.backups.map((b) => el('div', {className: 'backup'},
      el('div', {}, el('strong', {}, new Date(b.time).toLocaleString('de-DE')), el('div', {className: 'muted'}, b.text)),
      el('button', {onclick: () => {
        for (const f of fields) if (f.name in b.values) values[f.name] = b.values[f.name];
        notice('Werte vom ' + new Date(b.time).toLocaleString('de-DE') + ' stehen im Formular. Zum Schreiben auf „Änderungen prüfen“ klicken.');
        render(true);
        scrollTo(0, 0);
      }}, 'In das Formular laden')))) : null];

  function changedNow() {
    return fields.some((f) => Math.abs(values[f.name] - f.value) > 1e-9);
  }
}

function saveSettings() {
  const lines = ['Gelesen am ' + new Date(settings.read).toLocaleString('de-DE'), ...settings.list.map((s) => `${s.code}\t${s.name}\t${s.error || s.raw}` +
    (s.values || []).map((v) => `\n\t\t${v.name}: ${v.value}`).join(''))];
  const url = URL.createObjectURL(new Blob([lines.join('\n') + '\n'], {type: 'text/plain'}));
  el('a', {href: url, download: `bms-einstellungen-adresse-${settings.address}.txt`}).click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

// ----------------------------------------------------------- Neey-Einstellungen

const balancerName = (b) => {
  const pack = b.pack === null ? '' : packName(b.pack);
  return [b.name || 'Neey ' + b.mac, pack !== b.name && pack].filter(Boolean).join(', ');
};
const fieldText = (f, v) => f.options ? f.options[v] || 'Code ' + v : num(v, f.digits) + (f.unit ? ' ' + f.unit : '');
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
  return el('section', {className: 'card'}, el('h2', {}, 'Ergebnis'),
    el('p', {className: failed.length ? 'alert' : ''}, !failed.length
      ? 'Alle Änderungen sind geschrieben und wurden aus dem Balancer zurückgelesen.'
      : failed.some((r) => !r.actual)
        ? 'Das Zurücklesen ist fehlgeschlagen. Es ist nicht sicher, welche Werte im Balancer stehen. Bitte warte kurz, lade neu und vergleiche.'
        : 'Nicht alle Änderungen sind angekommen. Unten steht, was jetzt im Balancer eingestellt ist.'),
    el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, ['Einstellung', 'Vorher', 'Gewünscht', 'Jetzt im Balancer'].map((h) => el('th', {}, h)))),
      el('tbody', {}, list.map((r) => el('tr', {}, el('td', {}, r.name), el('td', {}, r.old), el('td', {}, r.wanted),
        el('td', {className: r.ok ? '' : 'bad'}, r.actual || 'unbekannt')))))));
}

function neeyReview() {
  const changed = neey.data.fields.filter(fieldChanged);
  return el('section', {className: 'card'}, el('h2', {}, 'Änderungen prüfen'),
    el('p', {}, 'Diese Werte werden in den Balancer ' + balancerName(state.config.balancers.find((b) => b.mac === neey.mac)) + ' geschrieben:'),
    el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, ['Einstellung', 'Bisher', 'Neu'].map((h) => el('th', {}, h)))),
      el('tbody', {}, changed.map((f) => el('tr', {}, el('td', {}, f.name),
        el('td', {}, fieldText(f, neey.data.values[f.key])), el('td', {}, el('strong', {}, fieldText(f, neey.values[f.key])))))))),
    neey.values.cell_count !== neey.data.values.cell_count
      ? el('p', {className: 'alert'}, 'Die Zellenzahl muss genau zu den angeschlossenen Zellen passen.') : null,
    el('p', {className: 'muted'}, 'Vorher werden die bisherigen Werte gesichert, danach liest das Programm den Balancer zur Kontrolle neu aus. Das dauert bis zu einer Minute. Die Handy-App muss geschlossen sein.'),
    el('div', {className: 'row'},
      el('button', {className: 'main', onclick: (e) => {
        const back = e.target.nextSibling;
        back.disabled = true;
        action(e.target, 'Wird geschrieben und zurückgelesen. Bitte warten …', async () => {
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
          return results.every((r) => r.ok) ? 'Geschrieben und geprüft.' : 'Bitte das Ergebnis ansehen.';
        });
      }}, 'Jetzt in den Balancer schreiben'),
      el('button', {onclick: () => { neey.review = false; render(true); }}, 'Zurück')));
}

const minutesLeft = () => state.neey_free > 90 ? `${Math.ceil(state.neey_free / 60)} Minuten` : `${state.neey_free} Sekunden`;

// Der ESP32 hält die Balancer fest. Für die Handy-App lässt er sie kurz los.
function freePart() {
  return el('section', {className: 'card'}, el('h2', {}, 'Bluetooth-Verbindung'),
    el('p', {id: 'neey-free-status', role: 'status'}),
    el('div', {className: 'row'}, el('button', {id: 'neey-free', onclick: (e) => action(e.target, state.neey_free ? 'Wird beendet …' : 'Wird freigegeben …', async () => {
      const minutes = state.neey_free ? 0 : 10;
      await api('POST', 'neey-free', {minutes});
      await refresh();
      freeStatus();
      return minutes ? 'Freigegeben. Jetzt kommst du mit der Handy-App an die Balancer. Schließ sie danach wieder.' : 'Freigabe beendet.';
    })})));
}

function freeText() {
  if (state.neey_free) return `Für die Handy-App freigegeben, noch ${minutesLeft()}. Danach verbindet sich der ESP32 von selbst wieder.`;
  if (!state.gateway) return 'Der ESP32 ist noch nicht verbunden.';
  if (!state.gateway.maxlinks) return 'Diese Firmware verbindet jeden Balancer nur kurz zum Lesen. In den Pausen kann sich jeder in Reichweite verbinden. Ab Firmware 0.3.0 hält der ESP32 die Verbindung dauerhaft.';
  const count = (link) => state.balancers.filter((b) => b.link === link).length;
  const held = count('on'), lost = count('off'), rest = count('');
  return `Dauerhaft verbunden: ${held} von ${state.balancers.length}. Dort kommt niemand mit der Handy-App heran.`
    + (lost ? ` ${lost} nicht erreichbar, der ESP32 versucht es weiter.` : '')
    + (rest ? ` ${rest} ohne Dauerverbindung, weil der ESP32 nur ${state.gateway.maxlinks} gleichzeitig schafft. Sie werden abwechselnd gelesen und sind dazwischen frei.` : '');
}

function freeStatus() {
  if (!$('neey-free')) return;
  $('neey-free-status').textContent = freeText();
  $('neey-free').textContent = state.neey_free ? 'Jetzt wieder verbinden' : 'Bluetooth 10 Minuten freigeben';
}

function viewNeey() {
  if (state.access.level < 2) return viewLogin('Zum Konfigurieren ist ein Passwort nötig.');
  const list = state.config.balancers;
  if (!list.length) {
    return [el('div', {className: 'card'}, el('h2', {}, 'Neey-Einstellungen'), el('p', {}, 'Es ist noch kein Balancer eingerichtet.'),
      el('p', {}, el('a', {href: '#einrichten'}, 'Zur Einrichtung')))];
  }
  if (!neey || !list.some((b) => b.mac === neey.mac)) loadNeey(list[0].mac);
  if (neey.review) return [el('div', {className: 'setup'}, neeyReview())];
  const body = [];
  if (neey.error) body.push(el('p', {className: 'alert'}, neey.error));
  else if (!neey.data) body.push(el('p', {className: 'muted'}, 'Wird geladen …'));
  else {
    body.push(el('div', {className: 'fields'}, neey.data.fields.map((f) => {
      if (f.options) {
        return el('label', {}, f.name, el('select', {onchange: (e) => { neey.values[f.key] = Number(e.target.value); }},
          f.options.map((text, i) => i >= f.min || i === neey.values[f.key]
            ? el('option', {value: i, selected: i === neey.values[f.key], disabled: i < f.min}, text) : null)));
      }
      const range = `${num(f.min, f.digits)} bis ${num(f.max, f.digits)}${f.unit ? ' ' + f.unit : ''}`;
      return el('label', {}, f.name, el('input', {type: 'number', min: f.min, max: f.max, step: 10 ** -f.digits, required: true,
        value: neey.values[f.key].toFixed(f.digits), oninput: (e) => { neey.values[f.key] = e.target.valueAsNumber; }}),
        el('span', {className: 'muted'}, range));
    })));
  }
  const buttons = el('div', {className: 'row'},
    neey.data && el('button', {className: 'main', type: 'submit'}, 'Änderungen prüfen'),
    el('button', {type: 'button', onclick: () => loadNeey(neey.mac)}, 'Neu laden'));
  const form = el('form', {className: 'card', onsubmit: (e) => {
    e.preventDefault();
    const changed = neey.data.fields.some(fieldChanged);
    notice(changed ? '' : 'Du hast noch nichts geändert.');
    neey.review = changed;
    neey.results = changed ? null : neey.results;
    render(true);
  }}, el('h2', {}, 'Einstellungen im Neey-Balancer'),
  el('div', {className: 'row'}, el('label', {}, 'Balancer', el('select', {onchange: (e) => { loadNeey(e.target.value); render(true); }},
    list.map((b) => el('option', {value: b.mac, selected: b.mac === neey.mac}, balancerName(b)))))),
  body, buttons);
  const backups = neey.data && neey.data.backups.length ? el('section', {className: 'card'}, el('h2', {}, 'Gesicherte frühere Werte'),
    el('p', {className: 'muted'}, 'Vor jedem Schreiben gesichert. „In das Formular laden“ schreibt noch nichts.'),
    neey.data.backups.map((b) => el('div', {className: 'backup'},
      el('div', {}, el('strong', {}, new Date(b.time).toLocaleString('de-DE')),
        el('div', {className: 'muted'}, neey.data.fields.map((f) => f.name.replace(/ \(.*/, '') + ' ' + fieldText(f, b.values[f.key])).join(' · '))),
      el('button', {onclick: () => {
        for (const f of neey.data.fields) if (b.values[f.key] >= f.min) neey.values[f.key] = b.values[f.key];
        notice('Werte vom ' + new Date(b.time).toLocaleString('de-DE') + ' stehen im Formular. Zum Schreiben auf „Änderungen prüfen“ klicken.');
        render(true);
        scrollTo(0, 0);
      }}, 'In das Formular laden')))) : null;
  return [el('div', {className: 'setup'}, neey.results && neeyResults(neey.results), freePart(), form, backups)];
}

// ------------------------------------------------------------------ Einrichten

const saveDraft = async () => {
  await api('PUT', 'config', draft);
  await refresh();
  draft = null;
  render(true);
  return 'Gespeichert.';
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
  const button = el('button', {className: 'main'}, 'Anmelden');
  return [el('form', {className: 'card login', onsubmit: (e) => {
    e.preventDefault();
    action(button, 'Passwort wird geprüft …', async () => {
      await api('POST', 'login', {password: input.value});
      loginNeeded = false;
      draft = null;
      await refresh();
      render(true);
    });
  }}, el('h2', {}, 'Anmelden'), el('p', {}, text),
  el('div', {className: 'row'}, el('label', {}, 'Passwort', input), button))];
}

function accessPart() {
  if (!access) access = {view: {on: state.access.view, password: ''}, config: {on: state.access.config, password: ''}};
  const part = (key, label) => [check(label, access[key], 'on', () => render(true)),
    access[key].on ? el('div', {className: 'row'}, field(state.access[key] ? 'Neues Passwort (leer = unverändert)' : 'Passwort (mindestens 8 Zeichen)',
      access[key], 'password', {type: 'password', autocomplete: 'new-password'})) : null];
  return el('section', {className: 'card'}, el('h2', {}, '7. Passwortschutz'),
    part('view', 'Passwort zum Ansehen verlangen'),
    part('config', 'Passwort zum Konfigurieren verlangen'),
    el('p', {className: 'muted'}, access.view.on && !access.config.on
      ? 'Wer das Passwort zum Ansehen kennt, darf dann auch konfigurieren.'
      : 'Das Passwort zum Konfigurieren erlaubt auch das Ansehen. Beide dürfen verschieden sein.'),
    el('p', {className: 'muted'}, 'Speichern meldet alle anderen Browser ab. Die Oberfläche selbst ist nicht verschlüsselt und gehört nur ins Heimnetz.'),
    el('div', {className: 'row'}, el('button', {className: 'main', onclick: (e) => action(e.target, 'Wird gespeichert …', async () => {
      await api('PUT', 'access', access);
      access = null;
      await refresh();
      render(true);
      return 'Passwortschutz gespeichert.';
    })}, 'Speichern')));
}

const saveButton = () => el('button', {className: 'main', onclick: (e) => action(e.target, 'Wird gespeichert …', saveDraft)}, 'Speichern');

function influxPart() {
  const c = draft.influx;
  return el('section', {className: 'card'}, el('h2', {}, '5. InfluxDB'),
    el('p', {id: 'influx-status', role: 'status'}),
    check('Messwerte in InfluxDB schreiben', c, 'enabled'),
    el('div', {className: 'row'},
      el('label', {}, 'Version', el('select', {onchange: (e) => { c.version = e.target.value; render(true); }},
        [['1', '1.x (z. B. 1.8)'], ['2', '2.x'], ['3', '3 (Core, Enterprise)']].map(([value, text]) =>
          el('option', {value, selected: c.version === value}, text)))),
      field('Adresse', c, 'url', {placeholder: `http://192.168.1.10:${c.version === '3' ? 8181 : 8086}`}),
      field(c.version === '2' ? 'Bucket' : 'Datenbank', c, 'database', {placeholder: 'bms'}),
      c.version === '2' ? field('Organisation', c, 'org') : null,
      field('Schreiben alle (s)', c, 'seconds', {type: 'number', min: 1, max: 3600})),
    el('div', {className: 'row'}, c.version === '1'
      ? [field('Benutzer (falls nötig)', c, 'user', {autocomplete: 'off'}), secret('Passwort', c, 'password')]
      : secret(c.version === '2' ? 'Token' : 'Token (falls nötig)', c, 'token')),
    check('Selbst signiertes Zertifikat annehmen (nur bei https)', c, 'insecure'),
    el('p', {className: 'muted'}, 'Mit http:// gehen Passwort und Token unverschlüsselt durchs Netz, mit https:// verschlüsselt.'
      + (c.version === '3' ? '' : c.version === '2' ? ' Den Bucket muss es schon geben.' : ' Die Datenbank muss es schon geben.')),
    el('div', {className: 'row'}, saveButton()));
}

function mqttPart() {
  const c = draft.mqtt;
  return el('section', {className: 'card'}, el('h2', {}, '6. MQTT'),
    el('p', {id: 'mqtt-status', role: 'status'}),
    check('Messwerte an einen MQTT-Broker senden', c, 'enabled'),
    check('Akkus und Neeys in Home Assistant anlegen (nur Anzeige)', c, 'home_assistant'),
    el('p', {className: 'muted'}, 'Für Home Assistant muss hier derselbe Broker stehen wie dort in der Integration „MQTT“.'),
    el('div', {className: 'row'},
      field('IP-Adresse des Brokers', c, 'host', {placeholder: '192.168.1.20'}),
      field('Port', c, 'port', {type: 'number', min: 1, max: 65535}),
      field('Thema', c, 'topic', {placeholder: 'bms-balancer', maxLength: 100}),
      field('Senden alle (s)', c, 'seconds', {type: 'number', min: 1, max: 3600})),
    el('div', {className: 'row'}, field('Benutzer (falls nötig)', c, 'user', {autocomplete: 'off'}), secret('Passwort', c, 'password')),
    check('Verschlüsselt (TLS, meist Port 8883)', c, 'tls', () => {
      if (c.tls && c.port === 1883) c.port = 8883;
      else if (!c.tls && c.port === 8883) c.port = 1883;
      render(true);
    }),
    check('Selbst signiertes Zertifikat annehmen (beim Victron Cerbo GX nötig)', c, 'insecure'),
    check('Broker soll sich die letzten Werte merken (Retain)', c, 'retain'),
    el('p', {className: 'muted'}, 'Ohne TLS geht das Passwort unverschlüsselt durchs Netz. Das Programm sendet nur eigene Themen und liest nichts vom Broker.'),
    el('div', {className: 'row'}, saveButton()));
}

function outputText(config, s) {
  if (!config.enabled) return ['Ausgeschaltet', 'muted'];
  const waiting = s.buffered ? ` ${s.buffered} Messpunkte warten.` : '';
  if (s.error) return [s.error + '.' + waiting, 'bad'];
  return s.ok ? [`Läuft, zuletzt ${age(s.ok)}.` + waiting, 'muted'] : ['Wartet auf Messwerte …', 'muted'];
}

// Hört zu, während ein anderes Programm am selben RS485 arbeitet.
function sniffPart() {
  const s = state.sniff;
  return el('div', {}, el('h3', {}, 'RS485 mithören'),
    el('p', {className: 'muted'}, 'Zeichnet auf, was andere am RS485 reden, zum Beispiel die Software des BMS-Herstellers. Die eigene Abfrage ist dabei angehalten, das Programm sendet nichts. ' +
      (state.config.driver === 'rn' ? 'Beim RN150 werden die Nachrichten erklärt.' : 'Bei diesem BMS-Typ werden die Daten roh gespeichert, erklärt werden sie nur beim RN150.')),
    s.started ? el('p', {id: 'sniff-status', role: 'status'}) : null,
    el('div', {className: 'row'},
      s.active ? null : el('button', {disabled: !state.config.gateway, onclick: (e) => action(e.target, '', async () => {
        await api('POST', 'sniff');
        await refresh();
        render(true);
        return 'Mithören läuft. Jetzt das andere Programm benutzen.';
      })}, s.started ? 'Neu mithören (ersetzt die letzte Aufzeichnung)' : 'Mithören starten'),
      s.started ? el('button', {className: 'main', onclick: (e) => action(e.target, 'Datei wird erstellt …', async () => {
        const {text} = await api('GET', 'sniff');
        const url = URL.createObjectURL(new Blob([text], {type: 'text/plain'}));
        el('a', {href: url, download: 'rs485-mitschnitt.txt'}).click();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
        return 'Datei gespeichert.';
      })}, 'Mitschnitt speichern') : null));
}

function sniffText(s) {
  if (s.error) return [s.error, 'bad'];
  const counts = s.raw ? `${s.other} Nachrichten.`
    : `${s.other} Nachrichten des anderen Programms samt Antworten, davon ${s.writes} Schreibbefehle. Akkus untereinander: ${s.routine}.`;
  if (!s.active) return ['Beendet. ' + counts, 'muted'];
  return [(s.other ? `Läuft, letzte ${age(s.last)}. ` : 'Läuft. ') + counts + (s.full ? ' Der Speicher ist voll, bitte speichern.' : ''), s.other ? '' : 'muted'];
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
  const plain = el('button', {onclick: (e) => action(e.target, 'Wird gespeichert …', async () => { esp = null; return saveDraft(); })}, 'Nur benutzen, ohne feste Verbindung');
  if (f.old) {
    return el('div', {className: 'found'}, el('p', {}, 'Dort antwortet ein ESP32, dessen Firmware noch keine feste Verbindung kennt. Nötig ist mindestens 0.2.0.'),
      el('p', {className: 'muted'}, 'Die Datei ', el('strong', {}, 'esp32-firmware-….bin'), ' aus dem ',
        el('a', {href: 'https://github.com/SvenPausH/BMS-Balancer-LAC/releases/latest', target: '_blank', rel: 'noopener'}, 'neuesten Release'),
        ' laden und einmal auf der Webseite des ESP32 unter „Einstellungen und Update“ hochladen. Danach hier wieder auf „Verbinden“ drücken.'),
      el('div', {className: 'row'}, plain));
  }
  const title = `${f.name} mit Firmware ${f.firmware} gefunden.`;
  if (f.state === 'paired') {
    return el('div', {className: 'found'}, el('p', {}, title + ' Er ist schon fest mit einem Go-Programm verbunden.'),
      el('p', {className: 'muted'}, 'Bitte dort lösen oder am Gerät: den Taster BOOT (IO0) im Betrieb 10 Sekunden halten und loslassen. Ohne Taster fünfmal hintereinander den Strom für etwa 4 Sekunden einschalten.'));
  }
  return el('form', {className: 'found', onsubmit: (e) => {
    e.preventDefault();
    espAction(e.target.querySelector('.main'), 'Wird verbunden …', async () => {
      await api('POST', 'gateway/pair', {gateway: draft.gateway, password: esp.password});
      esp = null;
      return 'Fest verbunden. Der ESP32 startet kurz neu.';
    });
  }}, el('p', {}, el('strong', {}, title + ' Dauerhaft verbinden?')),
  el('p', {className: 'muted'}, 'Beide tauschen dann einen Schlüssel aus. Die Webseite des ESP32 zeigt nur noch an, ändern geht nur hier. Lösen lässt sich die Verbindung hier oder am Gerät.'),
  f.own_password ? el('div', {className: 'row'}, field('Passwort der ESP32-Webseite (Benutzer admin)', esp, 'password', {type: 'password', autocomplete: 'off', required: true})) : null,
  el('div', {className: 'row'}, el('button', {className: 'main', type: 'submit'}, 'Ja, dauerhaft verbinden'), Object.assign(plain, {type: 'button'})));
}

// Zeilen der Karte „Versionen“: Text und ob es etwas Neues gibt.
function versionTexts() {
  const f = state.firmware, fw = (state.gateway || {}).fw;
  const latest = (v, newer) => newer ? `. Neu verfügbar: ${v}.` : v ? ', aktuell.' : '.';
  return [[`Go-Programm: ${state.version}` + latest(f.program, f.program_newer), f.program_newer],
    [fw ? `ESP32-Firmware: ${fw}` + latest(f.latest, f.newer) : 'ESP32-Firmware: nicht bekannt, der ESP32 ist nicht verbunden.', fw && f.newer],
    [f.error ? `Suche auf GitHub: ${f.error}.` : f.checked ? `Auf GitHub nachgesehen ${age(f.checked)}.` : 'Noch nicht auf GitHub nachgesehen.', false]];
}

function versionStatus() {
  if (!$('versions')) return;
  $('versions').replaceChildren(...versionTexts().map(([text, newer], i) =>
    el('p', {className: i === 2 ? 'muted' : ''}, newer ? el('strong', {}, text) : text)));
  $('program-update').hidden = !state.firmware.program_newer;
}

function versionPart() {
  return el('section', {className: 'card'}, el('h2', {}, 'Versionen und Updates'),
    el('div', {id: 'versions'}),
    el('p', {id: 'program-update', className: 'muted', hidden: true}, 'Das Go-Programm aktualisierst du dort, wo es läuft: bei Docker mit ',
      el('code', {}, 'docker compose pull'), ' und ', el('code', {}, 'docker compose up -d'), ', Watchtower macht das von selbst. ',
      el('a', {href: 'https://github.com/SvenPausH/BMS-Balancer-LAC/releases/latest', target: '_blank', rel: 'noopener'}, 'Was ist neu?')),
    check('Einmal am Tag auf GitHub nach neuen Versionen suchen', {on: !state.config.skip_firmware_check}, 'on', null, async (on) => {
      try {
        await api('PUT', 'config', {...state.config, skip_firmware_check: !on});
        if (draft) draft.skip_firmware_check = !on;
        await refresh();
      } catch (e) {
        notice('Fehler: ' + e.message);
      }
    }),
    el('div', {className: 'row'}, el('button', {onclick: (e) => espAction(e.target, 'GitHub wird gefragt …', async () => {
      await api('POST', 'gateway/firmware/check');
    })}, 'Jetzt suchen')));
}

function firmwarePart(paired) {
  const f = state.firmware, now = (state.gateway || {}).fw;
  const running = state.gateway_job.running;
  return [el('h3', {}, 'Firmware'),
    el('p', {}, (now ? `Im ESP32 läuft ${now}. ` : '') + (f.newer ? `Neu verfügbar: ${f.latest}.` : f.error ? f.error + '.'
      : f.latest ? `Auf GitHub gibt es ${f.latest}${f.latest === now ? ', also dieselbe' : ''}.` : f.checked ? 'Im neuesten Release liegt keine Firmware.' : '')),
    el('div', {className: 'row'},
      paired && f.newer ? el('button', {className: 'main', disabled: running, onclick: (e) => espAction(e.target, '', async () => { await api('POST', 'gateway/firmware/install'); })}, `Firmware ${f.latest} einspielen`) : null,
      paired ? el('label', {}, 'oder Datei von Hand', el('input', {type: 'file', accept: '.bin', disabled: running, onchange: (e) => {
        const file = e.target.files[0], mine = esp;
        mine.file = null;
        if (file) espAction(e.target, 'Datei wird geprüft …', async () => {
          try {
            mine.file = {data: file, version: (await api('POST', 'gateway/firmware/inspect', file)).version};
          } finally {
            render(true); // leert die Auswahl, sonst liesse sich dieselbe Datei nicht noch einmal waehlen
          }
        });
      }})) : null),
    paired && esp.file ? el('div', {className: 'found'},
      el('p', {}, `Firmware ${esp.file.version} ${esp.file.version === now ? 'noch einmal ' : ''}einspielen? `
        + (esp.file.version === now ? 'Genau diese Version läuft schon.' : now ? `Jetzt läuft ${now}.` : '')),
      el('p', {className: 'muted'}, 'Datei: ' + esp.file.data.name),
      el('div', {className: 'row'},
        el('button', {className: 'main', disabled: running, onclick: (e) => espAction(e.target, 'Datei wird gelesen …', async () => {
          const {data} = esp.file;
          esp.file = null;
          await api('POST', 'gateway/firmware/upload', data);
        })}, 'Ja, einspielen'),
        el('button', {onclick: () => { esp.file = null; render(true); }}, 'Abbrechen'))) : null,
    paired ? el('p', {className: 'muted'}, 'Eingespielt wird nur auf Knopfdruck. Läuft die neue Firmware nicht richtig an, nimmt der ESP32 wieder die alte.')
      : f.newer ? el('p', {className: 'muted'}, 'Zum Einspielen von hier aus zuerst fest verbinden.') : null];
}

function pairedPart() {
  if (!esp.settings && !esp.loading && !esp.error) loadEsp();
  const running = state.gateway_job.running, lost = !!state.gateway_error;
  const hello = (state.gateway || {}).hello;
  const form = (work, ...children) => el('form', {onsubmit: (e) => { e.preventDefault(); work(e.target.querySelector('button')); }}, children);
  return [
    el('p', {}, el('strong', {}, 'Fest verbunden' + (esp.name ? ' mit ' + esp.name : '')), '. ',
      hello === 'ok' ? 'Bekommt der ESP32 eine neue IP-Adresse, meldet er sich von selbst.'
        : hello === 'failed' ? 'Der ESP32 erreicht dieses Programm nicht von sich aus. Bekommt er eine neue IP-Adresse, trag sie bitte hier ein.' : ''),
    esp.release ? el('div', {className: 'found'},
      el('p', {}, 'Verbindung wirklich lösen? Die Webseite des ESP32 ist danach wieder offen, und jeder im Heimnetz kann seine Datenports benutzen.'),
      lost ? el('p', {className: 'muted'}, 'Der ESP32 ist gerade nicht erreichbar. „Nur hier vergessen“ löscht den Schlüssel im Programm, der ESP32 bleibt gesperrt und muss am Gerät gelöst werden: Taster BOOT (IO0) im Betrieb 10 Sekunden halten und loslassen, oder fünfmal hintereinander den Strom für etwa 4 Sekunden einschalten.') : null,
      el('div', {className: 'row'}, [false, lost ? true : null].filter((v) => v !== null).map((force) =>
        el('button', {disabled: running, onclick: (e) => espAction(e.target, 'Wird gelöst …', async () => {
          await api('POST', 'gateway/unpair', {force});
          esp = null;
          return force ? 'Schlüssel vergessen.' : 'Verbindung gelöst.';
        })}, force ? 'Nur hier vergessen' : 'Ja, lösen')),
      el('button', {onclick: () => { esp.release = false; render(true); }}, 'Abbrechen')))
      : el('div', {className: 'row'}, el('button', {disabled: running, onclick: () => { esp.release = true; render(true); }}, 'Verbindung lösen'),
        lost ? el('button', {disabled: running, onclick: (e) => probe(e.target)}, 'Neu verbinden') : null),
    esp.found ? foundPart() : null,
    esp.settings ? [
      form((button) => espAction(button, '', async () => {
        await api('PUT', 'gateway/wifi', esp.wifi);
        esp.wifi.password = '';
      }), el('h3', {}, 'WLAN des ESP32'),
      el('div', {className: 'row'}, field('WLAN-Name', esp.wifi, 'ssid', {maxLength: 32, required: true}),
        field('WLAN-Passwort', esp.wifi, 'password', {type: 'password', autocomplete: 'new-password', maxLength: 63}),
        el('button', {type: 'submit', disabled: running}, 'WLAN wechseln')),
      el('p', {className: 'muted'}, 'Der ESP32 probiert das neue WLAN erst aus. Klappt es nicht, benutzt er nach spätestens vier Minuten wieder das alte.')),
      form((button) => espAction(button, 'Wird gespeichert …', async () => {
        await api('PUT', 'gateway/settings', esp.settings);
        return 'Gespeichert. Der ESP32 startet kurz neu.';
      }), el('h3', {}, 'RS485-Anschluss des ESP32'),
      noPins() ? el('p', {className: 'alert'}, 'Die Pins sind noch nicht eingestellt. So lange ist der Anschluss aus und das BMS wird nicht gelesen.') : null,
      el('p', {className: 'muted'}, 'Die Pins hängen von der Platine und der Verdrahtung ab. Bei der Platine ESP32_Relay X1 passen RX 35 und TX 33. An GPIO16 hängt dort das Relais.'),
      el('div', {className: 'row'}, field('RX-Pin (GPIO)', esp.settings, 'rx', {type: 'number', min: 0, max: 39, required: true}),
        field('TX-Pin (GPIO)', esp.settings, 'tx', {type: 'number', min: 0, max: 39, required: true}),
        field('Baud', esp.settings, 'baud', {type: 'number', min: 1200, max: 115200}),
        field('Name im Netz', esp.settings, 'host', {maxLength: 31, pattern: '[A-Za-z0-9\\-]+', required: true}),
        el('button', {type: 'submit', disabled: running}, 'Speichern'))),
    ] : esp.error ? el('p', {}, 'Einstellungen des ESP32 nicht gelesen: ' + esp.error + ' ',
      el('button', {onclick: () => { esp.error = ''; render(true); }}, 'Noch einmal')) : el('p', {className: 'muted'}, 'Einstellungen des ESP32 werden gelesen …')];
}

const probe = (button) => action(button, 'ESP32 wird gesucht …', async () => {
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
  const save = () => el('button', {className: paired ? 'main' : '', onclick: (e) => action(e.target, 'Wird gespeichert …', saveDraft)}, 'Speichern');
  return el('section', {className: 'card'}, el('h2', {}, '1. Gateway (ESP32)'),
    el('div', {className: 'row'}, field('IP-Adresse', draft, 'gateway', {placeholder: '192.168.1.50'}),
      paired ? save() : el('button', {className: 'main', onclick: (e) => probe(e.target)}, 'Verbinden')),
    el('p', {id: 'gateway-status', role: 'status'}),
    el('p', {id: 'gateway-job', role: 'status'}),
    paired ? pairedPart() : esp.found ? foundPart() : null,
    paired ? null : el('details', {}, el('summary', {}, 'Ohne feste Verbindung benutzen'),
      el('p', {className: 'muted'}, 'Für ältere Firmware oder einen Schlüssel, der auf der Webseite des ESP32 von Hand eingetragen wurde.'),
      el('div', {className: 'row'}, secret('Schlüssel (falls eingerichtet)', draft, 'gateway_key'), save())),
    state.config.gateway ? firmwarePart(paired) : null);
}

function viewSetup() {
  if (state.access.level < 2) return viewLogin('Zum Konfigurieren ist ein Passwort nötig.');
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
  const bmsPart = el('section', {className: 'card'}, el('h2', {}, '2. BMS am RS485'),
    el('p', {}, draft.driver
      ? `Protokoll ${current.name}${current.tested ? '' : ' (ungetestet)'}, abgefragte Adressen: ${draft.addresses.map((a) => a === 255 ? 'alle gemeinsam' : a).join(', ')}`
      : 'Noch kein BMS eingerichtet.'),
    el('div', {className: 'row'}, el('label', {}, 'BMS-Typ', el('select', {id: 'bms-type', onchange: (e) => { searchFor = e.target.value; render(true); }},
      el('option', {value: '', selected: !wanted}, 'Automatisch suchen (probiert RN150 und PACE PC200)'),
      state.drivers.map((d) => el('option', {value: d.id, selected: d.id === searchFor}, d.name + (d.tested ? '' : ' (ungetestet)')))))),
    el('p', {className: 'muted'}, `Der ESP32 muss dafür auf ${(wanted || auto[0]).baud} Baud stehen (${state.config.gateway_paired ? 'oben unter „RS485-Anschluss des ESP32“' : 'Webseite des ESP32, „Einstellungen und Update“'}).`,
      wanted && wanted.id === 'pylontech' ? ' Steht am Hauptakku der erste kleine Schalter (DIP 1) oben, sind es 9600 Baud. Angeschlossen wird an „RS485“, nicht an „Console“.' : '',
      wanted && wanted.id === 'pylontech-console' ? ' „Console“ ist RS232: Statt des RS485-Wandlers gehört ein RS232-Wandler (MAX3232) an den ESP32. Angeschlossen wird am Hauptakku. Die Belegung steht in der Anleitung.' : '',
      wanted && !wanted.tested ? ' Dieses Protokoll ist nur mit Beispieldaten geprüft, noch nicht an einem echten BMS. Es liest nur und verstellt nichts.' : ''),
    el('div', {className: 'row'}, el('button', {className: 'main', disabled: !state.config.gateway, onclick: (e) =>
      action(e.target, 'BMS wird gesucht. Das kann eine Minute dauern.', async () => {
        found.bms = await api('POST', 'find-bms' + (searchFor ? '?driver=' + encodeURIComponent(searchFor) : ''));
        draft.driver = found.bms.driver;
        draft.addresses = found.bms.addresses;
        await saveDraft();
        return `Gefunden: ${found.bms.packs.length} Akku(s) mit ${found.bms.name}.`;
      })}, 'BMS suchen'),
      el('button', {onclick: (e) => action(e.target, '', async () => {
        await api('POST', state.paused ? 'resume' : 'pause');
        await refresh();
        render(true);
        return state.paused ? 'RS485 ist frei. Jetzt kann ein anderes Programm über das Gateway zugreifen.' : 'Abfrage läuft wieder.';
      })}, state.paused ? 'Abfrage fortsetzen' : 'Abfrage pausieren')),
    sniffPart(),
    draft.pack_names.length ? el('div', {className: 'row'}, draft.pack_names.map((p) =>
      field('Name für Adresse ' + p.address, p, 'name', {placeholder: 'Akku ' + p.address, maxLength: 40}))) : null);

  const packOptions = (b) => el('select', {onchange: (e) => { b.pack = e.target.value === '' ? null : Number(e.target.value); }},
    el('option', {value: ''}, 'keiner'),
    known.map((a) => el('option', {value: a, selected: b.pack === a}, packName(a))));
  const neeyPart = el('section', {className: 'card'}, el('h2', {}, '3. Neey-Balancer'),
    el('p', {className: 'muted'}, 'Die Handy-App muss geschlossen sein, sonst ist der Balancer belegt.'),
    el('div', {className: 'row'}, el('button', {className: 'main', disabled: !state.config.gateway, onclick: (e) =>
      action(e.target, 'Bluetooth-Geräte werden gesucht …', async () => {
        found.neey = await api('POST', 'find-neey');
        found.neey.sort((a, b) => b.rssi - a.rssi);
        render(true);
        return `${found.neey.length} Bluetooth-Geräte gefunden.`;
      })}, 'Balancer suchen')),
    found.neey ? el('div', {className: 'wide'}, el('table', {},
      el('thead', {}, el('tr', {}, ['Name', 'Adresse', 'Empfang', ''].map((h) => el('th', {}, h)))),
      el('tbody', {}, found.neey.map((d) => el('tr', {}, el('td', {}, d.name || 'ohne Namen'), el('td', {}, d.mac), el('td', {}, d.rssi + ' dBm'),
        el('td', {}, el('button', {disabled: draft.balancers.some((b) => b.mac === d.mac), onclick: () => {
          draft.balancers.push({mac: d.mac, type: d.type, name: '', pack: null});
          render(true);
        }}, 'Übernehmen'))))))) : null,
    draft.balancers.map((b, i) => el('div', {className: 'row'},
      field(b.mac, b, 'name', {placeholder: 'Name', maxLength: 40}),
      el('label', {}, 'gehört zu', packOptions(b)),
      el('button', {onclick: () => { draft.balancers.splice(i, 1); render(true); }}, 'Entfernen'))));

  const timing = el('section', {className: 'card'}, el('h2', {}, '4. Abfrage'),
    el('div', {className: 'row'},
      field('BMS alle (s)', draft, 'bms_seconds', {type: 'number', min: 1, max: 3600}),
      field('Neey alle (s)', draft, 'neey_seconds', {type: 'number', min: 5, max: 3600}),
      field('RS485-Wartezeit (ms)', draft, 'rs485_timeout', {type: 'number', min: 100, max: 10000})),
    el('div', {className: 'row'},
      el('button', {className: 'main', onclick: (e) => action(e.target, 'Wird gespeichert …', saveDraft)}, 'Alles speichern')));
  return [el('div', {className: 'setup'}, versionPart(), gateway, bmsPart, neeyPart, timing, influxPart(), mqttPart(), accessPart())];
}

// ------------------------------------------------------------------- Protokoll

// Aufzeichnung für die Fehlersuche: alles, was über RS485 und Bluetooth geht.
function debugPart() {
  const d = events.debug;
  const text = (label, key, rows, placeholder) => el('label', {className: 'full'}, label,
    el('textarea', {value: debug[key], rows, placeholder, oninput: (e) => { debug[key] = e.target.value; }}));
  const time = (t) => new Date(t).toLocaleString('de-DE');
  const change = (path, done) => (e) => action(e.target, '', async () => {
    await api('POST', path());
    await refresh();
    render(true);
    return done;
  });
  return el('section', {className: 'card'}, el('h2', {}, 'Debug-Aufzeichnung'),
    el('p', {}, 'Zeigt ein BMS oder Balancer falsche Werte oder antwortet es nicht? Die Aufzeichnung hält alle Nachrichten und die daraus gelesenen Werte fest, auch wenn kein Fehler gemeldet wird. Damit lässt sich das Programm für Geräte verbessern, die der Entwickler nicht selbst hat.'),
    d.active
      ? [el('p', {role: 'status'}, `Läuft bis ${time(d.until)}, bisher ${d.lines} Einträge. Jetzt am besten „BMS suchen“ oder die Seite öffnen, auf der etwas nicht stimmt.`),
        el('div', {className: 'row'}, el('button', {onclick: change(() => 'debug/stop', 'Aufzeichnung beendet.')}, 'Aufzeichnung beenden'))]
      : [d.started ? el('p', {role: 'status'}, `Letzte Aufzeichnung: ${time(d.started)} bis ${time(d.until)}, ${d.lines} Einträge.`) : null,
        state.access.level < 2 ? el('p', {className: 'muted'}, 'Zum Starten bitte unter „Einrichten“ anmelden.')
          : el('div', {className: 'row'}, el('label', {}, 'Dauer', el('select', {onchange: (e) => { debug.minutes = e.target.value; }},
            [['15', '15 Minuten'], ['60', '1 Stunde'], ['1440', '24 Stunden']].map(([value, name]) =>
              el('option', {value, selected: value === debug.minutes}, name)))),
          el('button', {className: d.started ? '' : 'main', onclick: change(() => 'debug/start?minutes=' + debug.minutes, 'Aufzeichnung läuft.')}, d.started ? 'Neu aufzeichnen (ersetzt die letzte)' : 'Aufzeichnung starten'))],
    d.started ? [text('BMS oder Balancer: genaue Bezeichnung und Version', 'device', 1, 'z. B. JK-B2A24S20P, Hardware 10.X'),
      text('Was stimmt nicht?', 'problem', 3, 'z. B. Der Strom wird zehnmal zu klein angezeigt.'),
      text('Richtige Werte laut App oder Display, zur selben Zeit', 'values', 3, 'z. B. 14:05 Uhr: 53,2 V, -12,4 A, 81 %, Zelle 1 3,325 V'),
      el('div', {className: 'row'}, el('button', {className: 'main', onclick: (e) => action(e.target, 'Datei wird erstellt …', async () => {
        const {text: log} = await api('GET', 'debug');
        const head = ['Gerät: ' + debug.device, 'Fehler: ' + debug.problem, 'Richtige Werte: ' + debug.values].join('\n');
        const url = URL.createObjectURL(new Blob([head + '\n\n' + log], {type: 'text/plain'}));
        el('a', {href: url, download: 'bms-debug.txt'}).click();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
        return 'Datei gespeichert. Sieh sie bitte kurz durch, bevor du sie weitergibst.';
      })}, 'Debug-Datei speichern'),
      el('a', {href: 'https://github.com/SvenPausH/BMS-Balancer-LAC/issues/new', target: '_blank', rel: 'noopener'}, 'Auf GitHub melden und Datei anhängen'))] : null,
    el('p', {className: 'muted'}, 'Passwörter, erkannte Seriennummern, Bluetooth- und IP-Adressen werden aus der Datei entfernt. Die Aufzeichnung liegt nur im Arbeitsspeicher und ist nach einem Neustart des Programms weg.'));
}

function viewLog() {
  if (!events) return [el('p', {className: 'muted'}, 'Protokoll wird geladen …')];
  const s = events.stats;
  const total = s.clean + s.mixed + s.disturbed + s.silent;
  const share = (n) => total ? `${n} (${num(n / total * 100, 1)} %)` : String(n);
  return [el('div', {className: 'setup'}, debugPart(), el('section', {className: 'card'}, el('h2', {}, 'Protokoll'),
    el('p', {}, 'Hält alle Fehler und Störungen mit den empfangenen Rohdaten fest. Zum Weitergeben als Datei speichern. Dabei werden Seriennummern, Bluetooth- und IP-Adressen entfernt.'),
    el('div', {className: 'row'}, el('a', {className: 'button', href: 'api/log'}, 'Protokoll speichern')),
    el('h3', {}, 'RS485 seit ' + new Date(s.since).toLocaleString('de-DE')),
    el('dl', {},
      row('Antwort ohne Störung', share(s.clean)),
      row('Antwort trotz anderer Daten', share(s.mixed)),
      row('Gestört, keine Antwort', share(s.disturbed)),
      row('Nichts empfangen', share(s.silent)),
      row('Fremde Nachrichten', String(s.foreign)),
      row('Anfragen mit unlesbaren Bytes', String(s.garbled))),
    el('p', {className: 'muted'}, 'Gezählt wird jeder Versuch. Nach einer Störung fragt das Programm noch einmal nach. Fremde Nachrichten kommen von den Akkus: Der Hauptakku fragt die anderen selbst ab. Diese Werte liest das Programm mit und fragt dann nicht noch einmal.'),
    el('h3', {}, 'Letzte Ereignisse, neueste zuerst'),
    el('div', {className: 'log'}, events.lines.length ? events.lines.slice().reverse().map((l) => el('div', {}, l)) : 'Noch keine.')))];
}

// ---------------------------------------------------------------------- Rahmen

function gatewayText() {
  if (!state.config.gateway) return 'Gateway nicht eingerichtet';
  if (state.gateway_error) return state.gateway_error;
  if (!state.gateway) return 'ESP32 wird verbunden …';
  const g = state.gateway;
  return `ESP32 verbunden, Firmware ${g.fw}, läuft seit ${Math.floor(g.uptime / 3600)} h ${Math.floor(g.uptime / 60) % 60} min, WLAN ${g.rssi} dBm` + (state.firmware.newer ? `, neue Firmware ${state.firmware.latest} verfügbar` : '');
}

const views = {'#akkus': viewPacks, '#einstellungen': viewSettings, '#verlauf': viewHistory, '#neey': viewNeey, '#einrichten': viewSetup, '#protokoll': viewLog};

// Nur Akkus und Protokoll zeichnen sich laufend neu, sonst gingen Eingaben verloren.
function render(force) {
  if (loginNeeded) {
    if (force) {
      $('program').textContent = $('gateway').textContent = $('footer').textContent = '';
      $('main').replaceChildren(...viewLogin('Zum Ansehen ist ein Passwort nötig.'));
    }
    return;
  }
  if (!state) return;
  $('logout').hidden = !(state.access.level === 2 ? state.access.config || state.access.view : state.access.view);
  const page = views[location.hash] ? location.hash : '#akkus';
  document.querySelectorAll('nav a').forEach((a) =>
    a.hash === page ? a.setAttribute('aria-current', 'page') : a.removeAttribute('aria-current'));
  $('program').textContent = (state.demo ? 'Demo mit simulierten Geräten · ' : '') + `Go-Programm ${state.version}`
    + (state.firmware.program_newer ? `, neue Version ${state.firmware.program} verfügbar` : '') + ' ·';
  $('gateway').textContent = gatewayText();
  $('gateway').className = state.gateway_error ? 'bad' : '';
  $('footer').textContent = `Version ${state.version}. BMS und Neey-Balancer verändert das Programm nur, wenn du es ausdrücklich bestätigst.`;
  if (state.busy && running) notice(state.busy + ' …');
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
    $('gateway-job').textContent = job.text.charAt(0).toUpperCase() + job.text.slice(1);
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
    notice('Das Programm antwortet nicht. Läuft es noch?');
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
addEventListener('hashchange', () => {
  draft = access = neey = searchFor = esp = history = settings = null;
  notice('');
  render(true);
  if (location.hash === '#protokoll') refresh().then(() => render(true)).catch(() => {});
});
refresh().then(() => render(true)).catch(() => {}).finally(tick);
