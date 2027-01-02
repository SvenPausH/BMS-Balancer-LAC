'use strict';

// Sprachen der Oberfläche. Die Texte im Programm sind deutsch, jede weitere
// Sprache ist eine Datei in lang/: links der deutsche Text, rechts die
// Übersetzung. Anleitung: lang/README.md.
//
// tr('Text') und tr`Text ${wert}` übersetzen Texte dieser Oberfläche,
// srv(text) fertige Texte, die das Go-Programm schickt, rich() Sätze mit
// eingebauten Elementen.

let language = 'de';
let texts = {};        // deutscher Text -> gewählte Sprache
let patterns = [];   // Texte mit Platzhaltern, zum Wiedererkennen in srv
let known = new Map(); // schon übersetzte Meldungen
const languageFiles = new Map(); // Kürzel -> Name

// Zahlen und Datum nach der genauen Vorgabe des Browsers, etwa en-GB oder en-US.
function locale() {
  const own = navigator.languages.find((l) => l.toLowerCase().split('-')[0] === language);
  return own || {de: 'de-DE', en: 'en-GB'}[language] || language;
}

// lookup übersetzt einen Text; Leerzeichen außen bleiben, wie sie sind.
function lookup(text) {
  const [, before, core, after] = /^(\s*)([^]*?)(\s*)$/.exec(text);
  return before + (texts[core] || core) + after;
}
const fill = (text, values) => text.replace(/\{(\d)\}/g, (all, i) => i < values.length ? values[i] : all);

function tr(text, ...values) {
  if (typeof text === 'string') return lookup(text);
  return fill(lookup(text.reduce((all, part, i) => `${all}{${i - 1}}${part}`)), values);
}

// Ein Satz mit Elementen an den Stellen {0}, {1} ...
const rich = (text, ...nodes) => tr(text).split(/(\{\d\})/).map((part) => /^\{\d\}$/.test(part) ? nodes[part[1]] : part);

// srv übersetzt eine fertige Meldung des Go-Programms. Sie enthält schon Werte
// und oft eine zweite Meldung, deshalb wird sie mit den Mustern verglichen und
// stückweise übersetzt. Was niemand kennt, bleibt deutsch.
function srv(text) {
  if (!text || language === 'de') return text;
  let out = known.get(text);
  if (out === undefined) {
    if (known.size > 5000) known.clear();
    out = translate(text);
    known.set(text, out);
  }
  return out;
}

function translate(text) {
  const exact = lookup(text);
  if (exact !== text || !/\p{L}{2}|\d/u.test(text)) return exact;
  const line = /^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+ )([^]+)$/.exec(text); // Zeile im Protokoll
  if (line) return line[1] + srv(line[2]);
  for (const p of patterns) {
    if (!text.includes(p.longest)) continue;
    const m = p.match.exec(text);
    if (m) return fill(p.to, p.order.reduce((all, n, i) => { all[n] = srv(m[i + 1]); return all; }, []));
  }
  const extra = /^([^]+) \(([^()]+)\)$/.exec(text);
  if (extra) return `${srv(extra[1])} (${srv(extra[2])})`;
  // Zusammengesetzte Meldungen: erst den längsten bekannten Anfang suchen,
  // sonst an der ersten Trennstelle teilen. Ein Punkt gehört zum Satz davor.
  const cuts = [...text.matchAll(/(\.?)(: |(?<=\.) |, | \| |; )/g)].map((m) => [m.index + m[1].length, m.index + m[0].length]);
  const cut = cuts.findLast(([end]) => texts[text.slice(0, end)]) || cuts[0];
  if (cut) return srv(text.slice(0, cut[0])) + text.slice(...cut) + srv(text.slice(cut[1]));
  if (/^.+[.!]$/.test(text)) return srv(text.slice(0, -1)) + text.slice(-1);
  const value = /^(\D+) (-?\d[\d,.]*(?: \S+)?)$/.exec(text); // "Alarm 5 %"
  if (value) return `${srv(value[1])} ${localNumbers(value[2])}`;
  return localNumbers(text);
}

// Das Go-Programm schreibt Zahlen und Datum deutsch: 3,650 V und 31.12.2026.
function localNumbers(text) {
  const date = /^(\d\d)\.(\d\d)\.(\d{4})( \d\d:\d\d(:\d\d)?)?$/.exec(text);
  if (date) {
    const [, d, m, y, time] = date;
    const t = new Date(`${y}-${m}-${d}T${time ? time.trim() : '00:00'}`);
    return isNaN(t) ? text : time ? t.toLocaleString(locale()) : t.toLocaleDateString(locale());
  }
  const comma = (0.5).toLocaleString(locale())[1];
  return text.replace(/^([-„]?\d+),(\d+)(?=$|[ %“])/, `$1${comma}$2`);
}

function useTexts(list) {
  texts = Object.assign(Object.create(null), list);
  known = new Map();
  patterns = Object.entries(texts)
    // „Akku {0}“ allein träfe auch selbst vergebene Namen wie „Akku links“.
    .filter(([from]) => /\{\d\}/.test(from) && from !== 'Akku {0}').map(([from, to]) => {
    const parts = from.split(/\{\d\}/);
    return {
      to, order: [...from.matchAll(/\{(\d)\}/g)].map((m) => Number(m[1])),
      size: parts.join('').length,
      longest: parts.reduce((a, b) => b.length > a.length ? b : a),
      match: new RegExp('^' + parts.map((p) => p.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('([^]*?)') + '$'),
    };
  }).sort((a, b) => b.size - a.size); // das genaueste Muster zuerst
}

const loadTexts = async (code) => {
  const r = await fetch(`lang/${code}.json`);
  if (!r.ok) throw new Error(r.statusText);
  return r.json();
};

// Fehlt in einer Sprache ein Text, erscheint er englisch, sonst deutsch.
async function setLanguage(code, remember) {
  try {
    const own = code === 'de' ? {} : await loadTexts(code);
    const english = code === 'de' || code === 'en' ? {} : await loadTexts('en');
    for (const key of Object.keys(own)) if (!own[key]) delete own[key];
    language = code;
    useTexts({...english, ...own});
    if (remember) localStorage.setItem('language', code);
  } catch (e) {
    console.error('Sprachdatei', code, e);
  }
  document.documentElement.lang = language;
  document.getElementById('language').value = language;
  for (const e of document.querySelectorAll('[data-text]')) e.textContent = tr(e.dataset.text);
}

// Beim Start: eigene Wahl, sonst Sprache des Browsers, sonst Englisch.
async function startLanguage() {
  const list = await fetch('lang/').then((r) => r.json()).catch(() => [{code: 'de', name: 'Deutsch'}]);
  for (const l of list) languageFiles.set(l.code, l.name);
  document.getElementById('language').replaceChildren(...list.map((l) => new Option(l.name, l.code)));
  const wishes = [localStorage.getItem('language'), ...navigator.languages.map((l) => l.toLowerCase().split('-')[0]), 'en', 'de'];
  await setLanguage(wishes.find((code) => languageFiles.has(code)));
}
