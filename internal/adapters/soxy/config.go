package soxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maximumTokenBytes = 16 << 10

// Settings is the Soxy endpoint shared by the scanner and the booking browser.
type Settings struct {
	URL   string
	Token string
}

// Configured reports whether both the address and the token are present.
func (settings Settings) Configured() bool {
	return settings.URL != "" && settings.Token != ""
}

// LoadSettings reads the scanner's saved Soxy settings. When the file does not
// exist it falls back to CINEKO_SOXY_URL and CINEKO_SOXY_API_TOKEN_FILE, the
// same order the embedded scanner uses. Missing settings are not an error.
func LoadSettings(path string, lookup func(string) (string, bool)) (Settings, error) {
	data, err := os.ReadFile(filepath.Clean(path)) // #nosec G304 -- application-owned scanner settings path.
	if errors.Is(err, os.ErrNotExist) {
		return settingsFromEnvironment(lookup)
	}
	if err != nil {
		return Settings{}, fmt.Errorf("read scanner Soxy settings: %w", err)
	}
	var stored struct {
		URL       string `json:"soxy_url"`
		Token     string `json:"token"`
		TokenFile string `json:"token_file"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return Settings{}, errors.New("scanner Soxy settings are not valid JSON")
	}
	settings := Settings{URL: strings.TrimSpace(stored.URL), Token: strings.TrimSpace(stored.Token)}
	if settings.Token == "" && strings.TrimSpace(stored.TokenFile) != "" {
		tokenPath := strings.TrimSpace(stored.TokenFile)
		if !filepath.IsAbs(tokenPath) {
			tokenPath = filepath.Join(filepath.Dir(path), tokenPath)
		}
		if settings.Token, err = readTokenFile(tokenPath); err != nil {
			return Settings{}, fmt.Errorf("read scanner Soxy token: %w", err)
		}
	}
	return settings, nil
}

func settingsFromEnvironment(lookup func(string) (string, bool)) (Settings, error) {
	value, _ := lookup("CINEKO_SOXY_URL")
	settings := Settings{URL: strings.TrimSpace(value)}
	tokenPath, _ := lookup("CINEKO_SOXY_API_TOKEN_FILE")
	tokenPath = strings.TrimSpace(tokenPath)
	if tokenPath == "" {
		return settings, nil
	}
	if !filepath.IsAbs(tokenPath) {
		return Settings{}, errors.New("CINEKO_SOXY_API_TOKEN_FILE must be an absolute path")
	}
	token, err := readTokenFile(tokenPath)
	if err != nil {
		return Settings{}, fmt.Errorf("read CINEKO_SOXY_API_TOKEN_FILE: %w", err)
	}
	settings.Token = token
	return settings, nil
}

// readTokenFile applies the scanner's secret-file rules so both readers accept
// or reject the same file.
func readTokenFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", errors.New("token file is unavailable")
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&^0o640 != 0 {
		return "", errors.New("token file must be a regular file with permissions no broader than 0640")
	}
	file, err := os.Open(path) // #nosec G304 -- operator-configured secret path.
	if err != nil {
		return "", errors.New("token file is unavailable")
	}
	defer func() { _ = file.Close() }()
	contents, err := io.ReadAll(io.LimitReader(file, maximumTokenBytes+1))
	if err != nil {
		return "", errors.New("token file is unreadable")
	}
	if len(contents) > maximumTokenBytes {
		return "", errors.New("token file exceeds the size limit")
	}
	token := strings.TrimSpace(string(contents))
	if token == "" {
		return "", errors.New("token file is empty")
	}
	return token, nil
}
