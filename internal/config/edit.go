package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"
)

// Editing the config file from the command line (#239). A change edits only
// the line of the key it changes, so comments and layout survive. The result
// is checked with the same Load the server uses before it replaces the file,
// and a file that would not load is never written.

// Kind is the type a plain setting takes on the command line.
type Kind int

const (
	KindString Kind = iota
	KindInt
	KindBool
	KindStringList
)

// plainSettings are the top-level keys that config set may change. Secrets
// (password, oidc.client_secret) and nested tables are not in it: they stay
// edited by hand, so they stay out of shell history.
var plainSettings = map[string]Kind{
	"host":                   KindString,
	"database_path":          KindString,
	"covers_dir":             KindString,
	"base_url":               KindString,
	"base_path":              KindString,
	"ffmpeg_path":            KindString,
	"log_level":              KindString,
	"ignored_articles":       KindString,
	"tls_cert":               KindString,
	"tls_key":                KindString,
	"username":               KindString,
	"port":                   KindInt,
	"db_cache_mb":            KindInt,
	"max_streams":            KindInt,
	"max_streams_per_user":   KindInt,
	"api_key_ttl_days":       KindInt,
	"api_key_idle_days":      KindInt,
	"analysis_upload_max_mb": KindInt,
	"allow_registration":     KindBool,
	"legacy_password_auth":   KindBool,
	"require_https":          KindBool,
	"music_dirs":             KindStringList,
}

// secretKeys are shown as "(set)" or "(unset)" by Get and cannot be set.
var secretKeys = map[string]bool{
	"password":           true,
	"oidc.client_secret": true,
}

// KeyKind reports the kind of a plain setting, and whether it is one.
func KeyKind(key string) (Kind, bool) {
	k, ok := plainSettings[key]
	return k, ok
}

// Get returns the value of key as written in the file, for display. Secrets are
// reported as "(set)" or "(unset)". Lists come back one item per element.
func Get(path, key string) ([]string, error) {
	var raw map[string]any
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		return nil, fmt.Errorf("reading config file %s: %w", path, err)
	}
	if secretKeys[key] {
		if lookup(raw, key) == nil {
			return []string{"(unset)"}, nil
		}
		return []string{"(set)"}, nil
	}
	v := lookup(raw, key)
	if v == nil {
		if _, ok := plainSettings[key]; !ok {
			return nil, fmt.Errorf("unknown setting %q", key)
		}
		return nil, nil // known, but not in the file: the default applies
	}
	switch x := v.(type) {
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			out = append(out, fmt.Sprint(e))
		}
		return out, nil
	default:
		return []string{fmt.Sprint(x)}, nil
	}
}

// lookup walks a dotted key through the decoded table.
func lookup(m map[string]any, key string) any {
	var cur any = m
	for _, part := range strings.Split(key, ".") {
		t, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = t[part]
		if !ok {
			return nil
		}
	}
	return cur
}

// Set changes a plain setting to value. It refuses secrets, nested keys,
// values of the wrong type and any file the result of which would not load.
func Set(path, key, value string) error {
	kind, ok := plainSettings[key]
	if !ok {
		return refusal(key)
	}
	if kind == KindStringList {
		return errors.New("music_dirs is a list: use config add or config remove")
	}
	enc, err := encodeScalar(kind, value)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return edit(path, func(lines []string) ([]string, error) {
		return replaceRootKey(lines, key, enc)
	})
}

// AddMusicDir adds a library folder to music_dirs. A relative path is made
// absolute from the current directory. Adding a folder twice is a no-op.
func AddMusicDir(path, dir string) error {
	return changeMusicDirs(path, func(dirs []string, abs string) []string {
		for _, d := range dirs {
			if d == abs {
				return dirs
			}
		}
		return append(dirs, abs)
	}, dir)
}

// RemoveMusicDir removes a folder from music_dirs. The last folder cannot be
// removed, because the server needs at least one.
func RemoveMusicDir(path, dir string) error {
	return changeMusicDirs(path, func(dirs []string, abs string) []string {
		out := dirs[:0:0]
		for _, d := range dirs {
			if d != abs {
				out = append(out, d)
			}
		}
		return out
	}, dir)
}

func changeMusicDirs(path string, change func([]string, string) []string, dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	var raw map[string]any
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		return fmt.Errorf("reading config file %s: %w", path, err)
	}
	var dirs []string
	if v, ok := raw["music_dirs"].([]any); ok {
		for _, e := range v {
			dirs = append(dirs, fmt.Sprint(e))
		}
	}
	enc, err := encodeScalar(KindStringList, strings.Join(change(dirs, abs), "\n"))
	if err != nil {
		return err
	}
	return edit(path, func(lines []string) ([]string, error) {
		return replaceRootKey(lines, "music_dirs", enc)
	})
}

// Check loads the file the way the server does and returns its warnings. An
// error means the server would refuse to start.
func Check(path string) ([]string, error) {
	c, err := Load(path)
	if err != nil {
		return nil, err
	}
	return c.Warnings, nil
}

func refusal(key string) error {
	if secretKeys[key] {
		return fmt.Errorf("%s is a secret: edit the file by hand, so it stays out of shell history", key)
	}
	if strings.Contains(key, ".") {
		return fmt.Errorf("%s is inside a table: edit the file by hand", key)
	}
	return fmt.Errorf("unknown or unsupported setting %q", key)
}

// encodeScalar renders value as TOML for the kind. Strings are encoded by the
// TOML encoder, so escaping is right. A list value is newline-separated.
func encodeScalar(kind Kind, value string) (string, error) {
	var v any
	switch kind {
	case KindInt:
		n, err := strconv.Atoi(value)
		if err != nil {
			return "", fmt.Errorf("%q is not a whole number", value)
		}
		v = n
	case KindBool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return "", fmt.Errorf("%q is not true or false", value)
		}
		v = b
	case KindStringList:
		items := []string{}
		for _, s := range strings.Split(value, "\n") {
			if s != "" {
				items = append(items, s)
			}
		}
		v = items
	default:
		v = value
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(map[string]any{"v": v}); err != nil {
		return "", err
	}
	return strings.TrimPrefix(strings.TrimSpace(buf.String()), "v = "), nil
}

// edit reads the file, applies change to its lines, validates the result and
// replaces the file atomically, keeping its mode and owner.
func edit(path string, change func([]string) ([]string, error)) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	out, err := change(lines)
	if err != nil {
		return err
	}
	content := strings.Join(out, "\n") + "\n"

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op after the rename
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), info.Mode().Perm()); err != nil {
		return err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if err := os.Chown(tmp.Name(), int(st.Uid), int(st.Gid)); err != nil {
			return fmt.Errorf("keeping the owner of %s: %w", path, err)
		}
	}
	if _, err := Load(tmp.Name()); err != nil {
		return fmt.Errorf("not written, the result would not load: %w", err)
	}
	return os.Rename(tmp.Name(), path)
}

// replaceRootKey sets key to the encoded value in the top-level part of the
// file, the part before the first [table]. An existing single-line value is
// replaced and its trailing comment kept; a missing key is added after the
// last top-level key. A value written over several lines is refused, because
// one line could not replace it without losing its layout.
func replaceRootKey(lines []string, key, encoded string) ([]string, error) {
	root := len(lines)
	for i, l := range lines {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "[") {
			root = i
			break
		}
	}
	for i := 0; i < root; i++ {
		name, rest, ok := splitKeyLine(lines[i])
		if !ok || name != key {
			continue
		}
		if multiLine(rest) {
			return nil, fmt.Errorf("%s spans several lines in the file: edit it by hand", key)
		}
		comment := trailingComment(rest)
		line := key + " = " + encoded
		if comment != "" {
			line += " " + comment
		}
		out := append([]string{}, lines...)
		out[i] = line
		return out, nil
	}
	// Not in the file yet: add it after the last top-level key, or at the top.
	insertAt := 0
	for i := 0; i < root; i++ {
		if _, _, ok := splitKeyLine(lines[i]); ok {
			insertAt = i + 1
		}
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:insertAt]...)
	out = append(out, key+" = "+encoded)
	out = append(out, lines[insertAt:]...)
	return out, nil
}

// splitKeyLine splits `key = value` into the key and the text after the `=`.
// It reports false for comments, blank lines and anything else.
func splitKeyLine(line string) (key, rest string, ok bool) {
	t := strings.TrimLeft(line, " \t")
	if t == "" || t[0] == '#' || t[0] == '[' {
		return "", "", false
	}
	eq := strings.IndexByte(t, '=')
	if eq <= 0 {
		return "", "", false
	}
	key = strings.TrimRight(t[:eq], " \t")
	if key == "" || strings.ContainsAny(key, " \t\"'") {
		return "", "", false
	}
	return key, t[eq+1:], true
}

// multiLine reports whether a value starts a multi-line string or an array
// that does not close on the same line.
func multiLine(rest string) bool {
	v := strings.TrimLeft(rest, " \t")
	if strings.HasPrefix(v, `"""`) || strings.HasPrefix(v, "'''") {
		return true
	}
	if strings.HasPrefix(v, "[") {
		depth := 0
		inStr := byte(0)
		for i := 0; i < len(v); i++ {
			c := v[i]
			switch {
			case inStr != 0:
				if c == '\\' && inStr == '"' {
					i++
				} else if c == inStr {
					inStr = 0
				}
			case c == '"' || c == '\'':
				inStr = c
			case c == '[':
				depth++
			case c == ']':
				depth--
			}
		}
		return depth > 0
	}
	return false
}

// trailingComment returns the `# …` part of a value line, outside strings.
func trailingComment(rest string) string {
	inStr := byte(0)
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		switch {
		case inStr != 0:
			if c == '\\' && inStr == '"' {
				i++
			} else if c == inStr {
				inStr = 0
			}
		case c == '"' || c == '\'':
			inStr = c
		case c == '#':
			return strings.TrimRight(rest[i:], " \t")
		}
	}
	return ""
}
