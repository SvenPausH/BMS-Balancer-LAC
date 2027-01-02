# Sprachen der Oberfläche / Web UI translations

**English:** Each language is one file here. To add one, no program code has to change:

1. Copy `en.json` to a new file named after the language code, for example `fr.json`
   (two or three lowercase letters).
2. Set `_name` to the name shown in the language menu, for example `"Français"`.
3. Translate the text on the **right** of each line. Never change the German text on the left,
   the program uses it to find the translation.
4. Keep placeholders such as `{0}` and `{1}`. They stand for values and may change their order.
5. You can leave lines out or leave the right side empty (`""`). Those texts appear in English.

Save the file as UTF-8 and open a pull request. To try it yourself, run
`go run . -demo 2` in the folder `server` and open http://localhost:8080.
`go test ./internal/app -run 'Language|English'` checks the files.

**Deutsch:** Jede Sprache ist hier eine Datei. Für eine neue muss kein Programmcode geändert
werden:

1. `en.json` kopieren und nach dem Sprachkürzel benennen, zum Beispiel `fr.json`
   (zwei oder drei Kleinbuchstaben).
2. Bei `_name` den Namen für das Sprachmenü eintragen, zum Beispiel `"Français"`.
3. Den Text **rechts** übersetzen. Den deutschen Text links nie ändern, daran findet das
   Programm die Übersetzung.
4. Platzhalter wie `{0}` und `{1}` behalten. Sie stehen für Werte, die Reihenfolge darf
   sich ändern.
5. Zeilen dürfen fehlen oder rechts leer bleiben (`""`). Diese Texte erscheinen englisch.

Für Deutsch gibt es keine Datei, weil die Texte im Programm deutsch sind.

## Für Änderungen am Programm

Texte in `app.js` stehen in `tr('…')`, mit Werten in ``tr`… ${wert}` ``. Meldungen aus dem
Go-Programm bleiben im Quellcode deutsch, `srv(…)` übersetzt sie beim Anzeigen. Jeder neue
oder geänderte Text braucht eine Zeile in `en.json`. Die Tests melden fehlende Texte aus
`app.js` und die meisten aus dem Go-Programm.
