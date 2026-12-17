package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// Settings is everything remembered between runs. Never credentials.
type Settings struct {
	Profile   string            `json:"profile"` // "" = default credential chain
	Region    string            `json:"region"`  // "" = the profile's region
	Favorites []string          `json:"favorites"`
	Pinned    []string          `json:"pinned"`  // "serviceID|resourceID"
	Recent    []string          `json:"recent"`  // service IDs, newest first
	Regions   map[string]string `json:"regions"` // last region picked per profile
	Range     string            `json:"range"`   // log and metric time window
	Sort      map[string]int    `json:"sort"`    // service ID → column+1
	History   []string          `json:"history"` // ":" lines, oldest first
	// Test events, messages and scripts: "type|id" → name → body.
	Saved map[string]map[string]string `json:"saved"`

	path string
}

func configDir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "atui")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".config", "atui")
}

func loadSettings(path string) (*Settings, error) {
	s := &Settings{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		// Refuse to start rather than overwrite favorites with defaults.
		return nil, errors.New(path + " is not valid JSON (fix or delete it): " + err.Error())
	}
	return s, nil
}

func (s *Settings) save() error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func toggle(list []string, v string) []string {
	if i := slices.Index(list, v); i >= 0 {
		return slices.Delete(list, i, i+1)
	}
	return append(list, v)
}

// profiles reads the AWS config and credentials files: profile name → its settings.
func profiles() map[string]map[string]string {
	home, _ := os.UserHomeDir()
	files := []struct {
		env, name string
		config    bool
	}{
		{"AWS_CONFIG_FILE", "config", true},
		{"AWS_SHARED_CREDENTIALS_FILE", "credentials", false},
	}
	out := map[string]map[string]string{}
	for _, f := range files {
		path := os.Getenv(f.env)
		if path == "" {
			path = filepath.Join(home, ".aws", f.name)
		}
		r, err := os.Open(path)
		if err != nil {
			continue
		}
		var cur map[string]string // nil outside a profile section
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			name, ok := strings.CutPrefix(line, "[")
			if !ok {
				if k, v, ok := strings.Cut(line, "="); ok && cur != nil {
					cur[strings.TrimSpace(k)] = strings.TrimSpace(v)
				}
				continue
			}
			cur = nil
			name, _, ok = strings.Cut(name, "]")
			if !ok {
				continue
			}
			name = strings.TrimSpace(name)
			// In config, only [default] and [profile x] are profiles (not sso-session etc).
			if f.config && name != "default" {
				if name, ok = strings.CutPrefix(name, "profile "); !ok {
					continue
				}
				name = strings.TrimSpace(name)
			}
			if out[name] == nil {
				out[name] = map[string]string{}
			}
			cur = out[name]
		}
		r.Close()
	}
	return out
}

// listProfiles returns the profile names found in the AWS config and credentials files.
func listProfiles() []string { return slices.Sorted(maps.Keys(profiles())) }

// signIn picks the CLI command that renews this profile's credentials, based on
// how the profile is set up. A nil command comes with the reason.
func signIn(profile string) ([]string, string) {
	if profile == "" {
		if os.Getenv("AWS_ACCESS_KEY_ID") != "" {
			return nil, "using keys from environment variables; renew them in your shell, or pick a profile"
		}
		profile = cmp.Or(os.Getenv("AWS_PROFILE"), "default")
	}
	all := profiles()
	name := profile
	for range 5 { // follow source_profile: a role signs in through its source
		p := all[name]
		switch {
		case p["sso_session"]+p["sso_start_url"]+p["sso_account_id"] != "":
			return []string{"sso", "login", "--profile", name}, ""
		case p["credential_process"] != "":
			return nil, name + " gets credentials from its credential_process; nothing to sign in to"
		case p["source_profile"] != "" && p["source_profile"] != name:
			name = p["source_profile"]
		case p["role_arn"] != "":
			return nil, name + " assumes a role automatically; nothing to sign in to"
		default:
			return []string{"configure", "--profile", name}, "" // access keys, or not set up yet
		}
	}
	return nil, "source_profile loop at " + profile
}

// export writes on-screen text to a new file in ~/Downloads (or the current directory).
func export(title, ext, text string) (string, error) {
	dir := "."
	if home, err := os.UserHomeDir(); err == nil {
		if d := filepath.Join(home, "Downloads"); isDir(d) {
			dir = d
		}
	}
	name := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' {
			return r
		}
		return '_'
	}, title)
	path := filepath.Join(dir, fmt.Sprintf("atui-%.60s-%s.%s", name, time.Now().Format("20060102-150405.000"), ext))
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, ansi.Strip(text))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(text)
	return path, errors.Join(err, f.Close())
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}
