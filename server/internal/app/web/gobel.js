'use strict';

// Aufteilung der Einstellungen wie in der Gobel-Software (RfnBMS Tools
// 1.01.02_17): dieselben Seiten, Gruppen, Bezeichnungen und Einheiten, damit
// sich beide nebeneinander vergleichen lassen.
//
// Zeile: [Bezeichnung dort, Feld hier, Erklärung falls anders als das Feld]
const temps = (high, low, a, b) => [
  [`${a} alarm(°C)`, `${high} Alarm`], [`${a} protect (°C)`, `${high} Schutz`], [`${a} protect recovery(°C)`, `${high} Rückkehr`],
  [`${b} alarm(°C)`, `${low} Alarm`], [`${b} protect (°C)`, `${low} Schutz`], [`${b} protect recovery(°C)`, `${low} Rückkehr`]];
const cellRows = [['Alarm volt(mV)', 'Alarm'], ['Protect1 volt(mV)', 'Schutz 1'], ['Delay_1(ms)', 'Schutz 1 Verzögerung'],
  ['recovery_1(mV)', 'Schutz 1 Rückkehr'], ['Protect2 volt(mV)', 'Schutz 2'], ['Delay_2(ms)', 'Schutz 2 Verzögerung'],
  ['recovery_2(mV)', 'Schutz 2 Rückkehr'], ['Release current(mA)', 'Freigabestrom']];
const packRows = [['Alarm volt(mV)', 'Alarm'], ['Protect1 volt(mV)', 'Schutz'], ['Delay_1(ms)', 'Verzögerung'],
  ['recovery_1(mV)', 'Rückkehr'], ['Release current(mA)', 'Freigabestrom']];

// Jede Seite besteht aus Reihen von Gruppen, wie dort angeordnet.
const GOBEL = [
  {page: 'Protect para', name: 'Schutzwerte', rows: [
    [{code: 'C0/01', title: 'Cell_OVP', rows: cellRows},
      {code: 'C0/02', title: 'Cell_UVP', rows: cellRows},
      {code: 'C0/06', title: 'CHG OC', rows: [['Alarm current(mA)', 'Alarm'], ['Protect1 current(mA)', 'Schutz'],
        ['Delay_1(ms)', 'Verzögerung'], ['Auto release(ms)', 'Automatische Freigabe nach'], ['Lock times', 'Sperre nach Versuchen'],
        ['Release current(mA)', 'Freigabestrom']]},
      {code: 'C0/07', title: 'Dsg OC1', rows: [['Alarm current(mA)', 'Alarm'], ['Protect_1.1 current(mA)', 'Schutz 1.1'],
        ['Delay_1.1(ms)', 'Schutz 1.1 Verzögerung'], ['Protect_1.2 current(mA)', 'Schutz 1.2'], ['Delay_1.2(ms)', 'Schutz 1.2 Verzögerung'],
        ['Auto release(ms)', 'Automatische Freigabe nach'], ['Lock times', 'Sperre nach Versuchen'], ['Release current(mA)', 'Freigabestrom']]},
      {code: 'C0/08', title: 'Dsg OC2+ SC', note: 'Protect2 current und Delay_2 liefert das BMS nicht. In der Gobel-Software stand dort 0.',
        rows: [['ShortCurrent(mA)', 'Kurzschlussstrom'], ['Delay (us)', 'Verzögerung'], ['Auto release(ms)', 'Automatische Freigabe nach'],
          ['Lock times', 'Sperre nach Versuchen'], ['Release current(mA)', 'Freigabestrom']]}],
    [{code: 'C0/04', title: 'Pack_OVP', rows: packRows},
      {code: 'C0/05', title: 'Pack_UVP', rows: packRows},
      {code: 'C0/09', title: 'Charging temp', rows: temps('Übertemperatur', 'Untertemperatur', 'OT', 'UT')},
      {code: 'C0/0A', title: 'Discharging temp', rows: temps('Übertemperatur', 'Untertemperatur', 'OT', 'UT')}],
    [{code: 'C0/0B', title: 'Ambient temp', rows: temps('Übertemperatur', 'Untertemperatur', 'OT', 'UT')},
      {code: 'C0/0C', title: 'MOS temp', rows: temps('Laden', 'Entladen', 'OTC', 'OTD')},
      {code: 'C0/0D', title: 'Heating-film temp', rows: temps('Heizfolie', '', 'OT', '').slice(0, 3)},
      {code: 'C0/03', title: 'Cell fail vol', rows: [['High vol(mV)', 'Obere Spannung'], ['Low vol(mV)', 'Untere Spannung']]},
      {code: 'C0/0E', title: 'SOC low!', rows: [['Alarm', 'Alarm'], ['SOC Endoff(%)', 'Abschaltung'], ['SOC Release(%)', 'Freigabe']]}],
  ]},
  {page: 'System para', name: 'Systemwerte', rows: [
    [{code: 'C2/03', title: 'Power parameter', rows: [['Sys self-loss(mW)', 'Eigenverbrauch'], ['Cell sleep vol(mV)', 'Schlafspannung Zelle'],
      ['Resting delay', 'Ruhezeit'], ['InspectTime(m)', 'Prüfzeit'], ['Cell SHIP vol(mV)', 'SHIP-Spannung Zelle']]},
    {code: 'C2/02', title: 'Current and Charging Para', rows: [['CurrentSensor(uR)', 'Stromsensor'], ['HW limitVoltage(mV)', 'Spannungsgrenze Hardware'],
      ['HW limitCurrent(mA)', 'Stromgrenze Hardware'], ['Inter-SOC threshold(%)', 'SOC-Schwelle'], ['CHG end current(mA)', 'Ladeschlussstrom']]},
    {code: 'B1/00', title: 'Function switch', note: 'Die Gobel-Software zeigt hier nur Knöpfe, nicht den Zustand. Die Zuordnung stammt aus der Protokollbeschreibung.',
      rows: [['Sound alarm', 'Signalton'], ['Alarm LED', 'Alarm-LED'], ['Staticbalanc', 'Ausgleich in Ruhe'], ['Balance', 'Ausgleich (BMS)'],
        ['SOC LED', 'Ladestand-LEDs'], ['Limit 5A', 'Strombegrenzung 5 A'], ['Limit 10A', 'Strombegrenzung 10 A']]}],
    [{code: 'C2/01', title: 'Pack setup', note: 'Die Gobel-Software rundet die Kapazitäten auf 500 mAh.',
      rows: [['Number of cells', 'Zellenzahl'], ['Cell type', 'Zelltyp'], ['Design_cap(mAH)', 'Nennkapazität'],
        ['Full_cap(mAH)', 'Volle Kapazität'], ['Remain capacity', 'Restkapazität'], ['Cycles', 'Zyklen']]},
    {code: 'C2/05', title: 'Communication setting', rows: [['Address', 'Adresse'], ['RS232 baudrate', 'RS232'], ['RS485 baudrate', 'RS485'],
      ['CAN baudrate(K)', 'CAN']]},
    {code: 'C2/04', title: 'Balance parameter', rows: [['Turn-on volt(mV)', 'Startspannung'], ['Turn-on volt-diff(mV)', 'Startdifferenz']]}],
    [{code: 'C2/0A', title: 'Pack production infor', rows: [['Pack SN', 'Text', 'Seriennummer des Akkus']]},
      {code: 'C2/06', title: 'BMS production info', rows: [['BMS SN', 'Text', 'Seriennummer des BMS']]},
      {code: 'C2/07', title: 'Version log', rows: [['Version log', 'Text', 'Softwareversion des BMS']]}],
    [{code: 'C2/09', title: 'RTC time setting', rows: [['Time', 'Uhr im BMS']]},
      {code: 'C2/08', title: 'Protocol version', rows: [['Protocol version', 'Version', 'Version des Protokolls']]}],
  ]},
  {page: 'Software settings', name: 'Wechselrichter', rows: [
    [{code: 'C2/40', title: 'Inverter protocol settings', rows: [['CAN', 'CAN-Protokoll Nr.'], ['RS485', 'RS485-Protokoll Nr.'],
      ['Chg cut-off volt (mV)', 'Ladeschlussspannung'], ['Max chg current (mA)', 'Max. Ladestrom'],
      ['Dsg cut-off volt (mV)', 'Entladeschlussspannung'], ['Max dsg current (mA)', 'Max. Entladestrom']]}],
  ]},
];

// gobelValue rechnet einen angezeigten Wert in die Schreibweise der
// Gobel-Software um: "3,650 V" wird "3650", "55,0 °C" wird "55".
function gobelValue(text, label) {
  if (text === 'LiFePO4') return 'Iron phosphate';
  const clock = /^(\d\d)\.(\d\d)\.(\d{4}) (.+)$/.exec(text);
  if (clock) return `${clock[3]}-${clock[2]}-${clock[1]} ${clock[4]}`;
  const named = /^\d+ \((.+)\)$/.exec(text);
  if (named) return named[1];
  const m = /^(-?\d+(?:,\d+)?) (V|A|Ah|mV|ms|µs|min|mW|µΩ|%|°C|Baud)$/.exec(text);
  if (!m) return text;
  const factor = {V: 1000, A: 1000, Ah: 1000}[m[2]] || (label.endsWith('(K)') ? 0.001 : 1);
  return String(Math.round(Number(m[1].replace(',', '.')) * factor * 1000) / 1000);
}
