package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const sampleConfig = `# Library
music_dirs = ["/srv/music"] # the tunes

# Server
port = 4533
host = "0.0.0.0"

[site]
name = "Mine"
`

// writeSample writes content to a fresh 0600 config file and returns its path.
func writeSample(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tinysonic.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A changed value replaces its line only: comments and the layout around it stay.
func TestSetPortKeepsCommentsAndLayout(t *testing.T) {
	path := writeSample(t, sampleConfig)
	if err := Set(path, "port", "4600"); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, path)
	want := strings.Replace(sampleConfig, "port = 4533", "port = 4600", 1)
	if got != want {
		t.Fatalf("file changed beyond the port line:\n%s", got)
	}
	c, err := Load(path)
	if err != nil || c.Port != 4600 {
		t.Fatalf("Load after set: port %d, err %v", c.Port, err)
	}
}

// A string value is written as valid TOML, even with quotes in it.
func TestSetStringIsEncoded(t *testing.T) {
	path := writeSample(t, sampleConfig)
	if err := Set(path, "ignored_articles", `The "Quoted" L'`); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.IgnoredArticles != `The "Quoted" L'` {
		t.Fatalf("ignored_articles = %q, err %v", c.IgnoredArticles, err)
	}
}

// Bad values are refused and the file is not touched.
func TestSetRejectsInvalidValues(t *testing.T) {
	for _, c := range []struct{ key, value string }{
		{"port", "70000"},
		{"port", "abc"},
		{"require_https", "maybe"},
		{"log_level", "loud"},
		{"base_path", "folksonic"},
	} {
		path := writeSample(t, sampleConfig)
		if err := Set(path, c.key, c.value); err == nil {
			t.Errorf("%s=%s was accepted", c.key, c.value)
		}
		if got := readFile(t, path); got != sampleConfig {
			t.Errorf("%s=%s changed the file", c.key, c.value)
		}
	}
}

// Secrets and nested keys are never set from the command line.
func TestSetRefusesSecretsAndNestedKeys(t *testing.T) {
	for _, key := range []string{"password", "oidc.client_secret", "site.name", "analysis.tools"} {
		path := writeSample(t, sampleConfig)
		if err := Set(path, key, "x"); err == nil {
			t.Errorf("%s was accepted", key)
		}
		if got := readFile(t, path); got != sampleConfig {
			t.Errorf("%s changed the file", key)
		}
	}
}

// A key missing from the file is added among the top-level keys, not in a table.
func TestSetMissingKeyGoesToTopLevel(t *testing.T) {
	path := writeSample(t, sampleConfig)
	if err := Set(path, "log_level", "debug"); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, path)
	if !strings.Contains(got, "log_level = \"debug\"\n[site]") && !strings.Contains(got, "log_level = \"debug\"\n\n[site]") {
		if i := strings.Index(got, "log_level"); i < 0 || i > strings.Index(got, "[site]") {
			t.Fatalf("log_level added inside a table:\n%s", got)
		}
	}
	c, err := Load(path)
	if err != nil || c.LogLevel != "debug" {
		t.Fatalf("Load: log_level %q, err %v", c.LogLevel, err)
	}
}

// AddMusicDir stores an absolute path, keeps the comment on the line, and adding
// the same folder again changes nothing.
func TestAddMusicDirKeepsComment(t *testing.T) {
	path := writeSample(t, sampleConfig)
	if err := AddMusicDir(path, "/mnt/nas/albums"); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, path)
	if !strings.Contains(got, `music_dirs = ["/srv/music", "/mnt/nas/albums"] # the tunes`) {
		t.Fatalf("music_dirs line:\n%s", got)
	}
	if err := AddMusicDir(path, "/mnt/nas/albums"); err != nil {
		t.Fatal(err)
	}
	if readFile(t, path) != got {
		t.Fatal("adding a folder twice changed the file")
	}
}

// A relative folder is made absolute; RemoveMusicDir takes one out; the last
// folder cannot be removed, and the file stays as it was.
func TestAddAndRemoveMusicDir(t *testing.T) {
	path := writeSample(t, sampleConfig)
	if err := AddMusicDir(path, "tunes"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || len(c.MusicDirs) != 2 || !filepath.IsAbs(c.MusicDirs[1]) {
		t.Fatalf("after add: %v, err %v", c.MusicDirs, err)
	}
	if err := RemoveMusicDir(path, "/srv/music"); err != nil {
		t.Fatal(err)
	}
	c, err = Load(path)
	if err != nil || len(c.MusicDirs) != 1 {
		t.Fatalf("after remove: %v, err %v", c.MusicDirs, err)
	}
	before := readFile(t, path)
	if err := RemoveMusicDir(path, c.MusicDirs[0]); err == nil {
		t.Fatal("the last music folder was removed")
	}
	if readFile(t, path) != before {
		t.Fatal("refused removal changed the file")
	}
}

// A music_dirs value written over several lines is refused rather than flattened.
func TestMultiLineListIsRefused(t *testing.T) {
	multi := strings.Replace(sampleConfig, `music_dirs = ["/srv/music"] # the tunes`,
		"music_dirs = [\n  \"/srv/music\",\n]", 1)
	path := writeSample(t, multi)
	if err := AddMusicDir(path, "/mnt/x"); err == nil {
		t.Fatal("a multi-line list was edited")
	}
	if readFile(t, path) != multi {
		t.Fatal("refused edit changed the file")
	}
}

// The file keeps its mode, and an edit never leaves a temporary file behind.
func TestEditKeepsModeAndLeavesNoTemp(t *testing.T) {
	path := writeSample(t, sampleConfig)
	if err := Set(path, "port", "4601"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode after set: %v, err %v", info.Mode().Perm(), err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temporary files left: %d entries", len(entries))
	}
}

// Get shows plain values and lists, and masks secrets.
func TestGetValuesAndSecrets(t *testing.T) {
	// password must sit before [site], or it is read as site.password.
	withSecrets := strings.Replace(sampleConfig, "[site]", "password = \"hunter2\"\n\n[site]", 1)
	path := writeSample(t, withSecrets)
	for key, want := range map[string][]string{
		"port":               {"4533"},
		"music_dirs":         {"/srv/music"},
		"password":           {"(set)"},
		"oidc.client_secret": {"(unset)"},
		"log_level":          nil,
	} {
		got, err := Get(path, key)
		if err != nil {
			t.Errorf("Get(%s): %v", key, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("Get(%s) = %v, want %v", key, got, want)
		}
	}
	if _, err := Get(path, "no_such_key"); err == nil {
		t.Error("an unknown key was accepted")
	}
	if strings.Contains(readFile(t, path), "hunter2") == false {
		t.Fatal("test setup: password not in file")
	}
	got, _ := Get(path, "password")
	for _, v := range got {
		if strings.Contains(v, "hunter2") {
			t.Fatal("Get printed a secret")
		}
	}
}
