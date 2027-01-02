package app

import (
	"encoding/json"
	"io/fs"
	"path"
	"regexp"
	"strings"
)

// language ist eine waehlbare Sprache der Oberflaeche.
type language struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

var languageFile = regexp.MustCompile(`^[a-z]{2,3}\.json$`)

// languageList findet die Sprachdateien in web/lang. Deutsch braucht keine,
// weil die Texte im Programm deutsch sind. Eine neue Datei reicht, um eine
// Sprache anzubieten.
func languageList(files fs.FS) []language {
	list := []language{{"de", "Deutsch"}}
	entries, _ := fs.ReadDir(files, "lang")
	for _, e := range entries {
		if !languageFile.MatchString(e.Name()) {
			continue
		}
		code := strings.TrimSuffix(e.Name(), ".json")
		b, err := fs.ReadFile(files, path.Join("lang", e.Name()))
		texts := map[string]string{}
		if err != nil || json.Unmarshal(b, &texts) != nil {
			continue
		}
		name := texts["_name"]
		if name == "" {
			name = code
		}
		list = append(list, language{code, name})
	}
	return list
}
