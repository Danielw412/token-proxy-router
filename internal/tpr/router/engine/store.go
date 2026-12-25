package engine

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ResolvePath expands "~" and leaves relative paths relative to the working
// directory.
func ResolvePath(p string) string {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimLeft(strings.TrimPrefix(p, "~"), `/\`))
		}
	}
	return filepath.Clean(p)
}

// LoadState reads persisted state. A missing file is not an error.
func LoadState(path string) (State, bool, error) {
	raw, err := os.ReadFile(ResolvePath(path))
	if errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return State{}, false, fmt.Errorf("parse state %s: %w", path, err)
	}
	return st, true, nil
}

// SaveState writes state atomically (temp file + rename) with 0600 perms.
func SaveState(path string, st State) error {
	s := snapshot{State: st}
	for id, b := range st.Families {
		if b != nil {
			s.families = append(s.families, savedFamily{id, *b})
		}
	}
	for id, l := range st.Links {
		s.links = append(s.links, savedLink{id, l})
	}
	return s.save(path)
}

// Save writes the state to path if it changed since the last save or export.
func (e *Engine) Save(path string) (saved bool, err error) {
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	s, dirty := e.snapshot(false)
	if !dirty {
		return false, nil
	}
	if err = s.save(path); err != nil {
		e.MarkDirty()
		return false, err
	}
	return true, nil
}

func (s *snapshot) save(path string) error {
	path = ResolvePath(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	// Windows has no owner-only mode bits, and the data folder's ACL covers it.
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return err
	}
	if err := s.encode(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// encode writes the state as JSON. Sessions and links can number in the thousands
// and are written on every save, so they are formatted here rather than by
// encoding/json. TestSavedStateIsPlainJSON checks that the result is the same.
func (s *snapshot) encode(out io.Writer) error {
	type fields State
	rest, err := json.Marshal(struct {
		fields
		Families *struct{} `json:"families,omitempty"` // written below
		Links    *struct{} `json:"links,omitempty"`
	}{fields: fields(s.State)})
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(out, 64<<10)
	_, _ = w.Write(rest[:len(rest)-1]) // without the closing brace
	_, _ = w.WriteString(`,"families":{`)
	for i := range s.families {
		f := &s.families[i]
		b := appendKey(w.AvailableBuffer(), f.id, i)
		b = appendString(append(b, `"account":`...), f.Account)
		b = appendTime(append(b, `,"bound_at":`...), f.BoundAt, &err)
		b = appendTime(append(b, `,"last_seen":`...), f.LastSeen, &err)
		b = strconv.AppendInt(append(b, `,"requests":`...), f.Requests, 10)
		if !f.DetourSince.IsZero() {
			b = appendTime(append(b, `,"detour_since":`...), f.DetourSince, &err)
		}
		if f.Last != "" {
			b = appendString(append(b, `,"last":`...), f.Last)
		}
		_, _ = w.Write(append(b, '}'))
	}
	_, _ = w.WriteString(`},"links":{`)
	for i := range s.links {
		l := &s.links[i]
		b := appendKey(w.AvailableBuffer(), l.id, i)
		b = appendString(append(b, `"parent":`...), l.Parent)
		b = appendTime(append(b, `,"seen":`...), l.Seen, &err)
		_, _ = w.Write(append(b, '}'))
	}
	_, _ = w.WriteString("}}\n")
	if err != nil {
		return err
	}
	return w.Flush() // reports the first failed write
}

// appendKey starts the i-th member of a JSON object, whose value is an object.
func appendKey(b []byte, key string, i int) []byte {
	if i > 0 {
		b = append(b, ',')
	}
	return append(appendString(b, key), ':', '{')
}

func appendString(b []byte, s string) []byte {
	for i := range len(s) {
		if c := s[i]; c < ' ' || c > '~' || c == '"' || c == '\\' {
			quoted, _ := json.Marshal(s) // a string always encodes
			return append(b, quoted...)
		}
	}
	return append(append(append(b, '"'), s...), '"')
}

// appendTime writes a time as encoding/json does. A time that has no such form
// sets err.
func appendTime(b []byte, t time.Time, err *error) []byte {
	b = append(b, '"')
	b, errTime := t.AppendText(b)
	if errTime != nil && *err == nil {
		*err = errTime
	}
	return append(b, '"')
}
