package app

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

var placeholder = regexp.MustCompile(`\{\d\}`)

func readLanguage(t *testing.T, name string) map[string]string {
	t.Helper()
	b, err := webFiles.ReadFile("web/lang/" + name)
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	if err := json.Unmarshal(b, &texts); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return texts
}

// Jede Sprachdatei darf nur Texte enthalten, die es gibt, und muss die
// Platzhalter behalten. Fehlende Texte sind erlaubt, sie erscheinen englisch.
func TestLanguageFiles(t *testing.T) {
	english := readLanguage(t, "en.json")
	entries, err := fs.ReadDir(webFiles, "web/lang")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if !languageFile.MatchString(e.Name()) {
			t.Errorf("%s: Name muss ein Sprachkürzel aus Kleinbuchstaben sein, etwa fr.json", e.Name())
		}
		texts := readLanguage(t, e.Name())
		if texts["_name"] == "" {
			t.Errorf("%s: _name fehlt", e.Name())
		}
		for from, to := range texts {
			if _, ok := english[from]; !ok {
				t.Errorf("%s: %q steht nicht in en.json", e.Name(), from)
			}
			want, got := placeholder.FindAllString(from, -1), placeholder.FindAllString(to, -1)
			slices.Sort(want)
			slices.Sort(got)
			if to != "" && !slices.Equal(want, got) {
				t.Errorf("%s: Platzhalter passen nicht: %q und %q", e.Name(), from, to)
			}
		}
	}
}

// Was app.js und gobel.js anzeigen, muss in en.json stehen.
func TestEnglishComplete(t *testing.T) {
	english := readLanguage(t, "en.json")
	read := func(name string) string {
		b, err := webFiles.ReadFile("web/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	check := func(where, text string) {
		if text = strings.TrimSpace(text); text == "" {
			return
		}
		if _, ok := english[text]; !ok {
			t.Errorf("%s: in lang/en.json fehlt %q", where, text)
		}
	}
	js := read("app.js")
	for _, m := range regexp.MustCompile(`\b(?:tr|rich)\('([^']*)'`).FindAllStringSubmatch(js, -1) {
		check("app.js", m[1])
	}
	for i := 0; ; {
		at := strings.Index(js[i:], "tr`")
		if at < 0 {
			break
		}
		i += at + 3
		check("app.js", templateKey(js[i:]))
	}
	for _, m := range regexp.MustCompile(`data-text="([^"]*)"`).FindAllStringSubmatch(read("index.html"), -1) {
		check("index.html", m[1])
	}
	gobel := read("gobel.js")
	for _, m := range regexp.MustCompile(`(?:note|name): '([^']*)'|\['[^']*', '[^']*', '([^']*)'\]`).FindAllStringSubmatch(gobel, -1) {
		check("gobel.js", m[1]+m[2])
	}
}

// templateKey macht aus "von ${a} bis ${b}` ..." den Text "von {0} bis {1}".
func templateKey(s string) string {
	var key strings.Builder
	depth, n := 0, 0
	for i := 0; i < len(s); i++ {
		switch {
		case depth == 0 && s[i] == '`':
			return key.String()
		case depth == 0 && strings.HasPrefix(s[i:], "${"):
			key.WriteString("{" + strconv.Itoa(n) + "}")
			n++
			depth = 1
			i++
		case depth == 0:
			key.WriteByte(s[i])
		case s[i] == '{':
			depth++
		case s[i] == '}':
			depth--
		}
	}
	return key.String()
}

// Meldungen aus dem Go-Programm erkennt die Oberfläche am deutschen Text. Der
// Test sucht deutsche Texte im Quellcode, die in en.json fehlen. Er erkennt sie
// an Umlauten und häufigen Wörtern, findet also nicht jeden.
func TestEnglishServerTexts(t *testing.T) {
	english := readLanguage(t, "en.json")
	all := strings.Join(slices.Sorted(maps.Keys(english)), "\n")
	german := regexp.MustCompile(`[äöüÄÖÜß„]|\b(der|die|das|dem|den|ist|nicht|kein|keine|bitte|Bitte|und|oder|nur|noch|wird|von|zu|mit|für)\b`)
	verb := regexp.MustCompile(`%%|%[#+ 0-]*[\d.]*[a-zA-Z]`)
	// Nur in Dateien, auf der Konsole oder in Home Assistant zu sehen.
	skipFiles := []string{"homeassistant.go", "sniff.go"}
	skipTexts := []string{"BMS-Balancer-LAC %s", "RS485 seit %s", "RS485 Versuch %d, %d ms: %s%s", "BMS-Protokoll: ", "XX in Rohdaten",
		"... %d Zeilen", "gültige Antwort", "keine gültige Antwort", "Protokolldatei"}
	for _, dir := range []string{".", "../bms", "../gateway", "../neey", "../output"} {
		names, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") || slices.Contains(skipFiles, filepath.Base(name)) {
				continue
			}
			src, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text, _ := strconv.Unquote(lit.Value)
				if !german.MatchString(text) || slices.ContainsFunc(skipTexts, func(s string) bool { return strings.HasPrefix(text, s) }) {
					return true
				}
				// %s wird zu {0}; ein Textstück darf Teil eines längeren Eintrags sein.
				for first := 0; first < 8; first++ {
					i := first - 1
					key := verb.ReplaceAllStringFunc(text, func(v string) string {
						if v == "%%" {
							return "%"
						}
						i++
						return "{" + strconv.Itoa(i) + "}"
					})
					key = strings.TrimSpace(key)
					if strings.Contains(all, key) || strings.Contains(all, strings.TrimSuffix(key, ": {"+strconv.Itoa(first)+"}")) ||
						strings.Contains(all, strings.Trim(key, " .:|(")) {
						return true
					}
				}
				t.Errorf("%s: in lang/en.json fehlt %q", name, text)
				return true
			})
		}
	}
}

func TestLanguageList(t *testing.T) {
	// Eine neue Datei genügt, damit eine Sprache wählbar ist.
	got := languageList(fstest.MapFS{
		"lang/en.json":   {Data: []byte(`{"_name":"English"}`)},
		"lang/fr.json":   {Data: []byte(`{"_name":"Français"}`)},
		"lang/it.json":   {Data: []byte(`kaputt`)},
		"lang/README.md": {Data: []byte(`x`)},
	})
	if want := []language{{"de", "Deutsch"}, {"en", "English"}, {"fr", "Français"}}; !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	// Auch die Anmeldeseite braucht die Sprachen, also ohne Passwort.
	a, err := New(filepath.Join(t.TempDir(), "config.json"), 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	a.access.cfg.View = "x"
	for _, path := range []string{"/lang/", "/lang/en.json"} {
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "English") {
			t.Errorf("%s: %d %.80s", path, w.Code, w.Body)
		}
	}
}
