package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The container listens on every interface, where a development user would
// sign in anyone who reaches it, so the compose file must not set one by
// default.
func TestComposeLeavesTheDevelopmentUserEmpty(t *testing.T) {
	t.Parallel()
	compose, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	setting := regexp.MustCompile(`(?m)^\s*CINEKO_SERVER_DEV_USER:\s*(.*)$`).FindSubmatch(compose)
	if setting == nil {
		t.Fatal("docker-compose.yml does not pass CINEKO_SERVER_DEV_USER")
	}
	if value := strings.TrimSpace(string(setting[1])); value != "${CINEKO_SERVER_DEV_USER:-}" {
		t.Fatalf("CINEKO_SERVER_DEV_USER = %s, want an empty default", value)
	}
	if strings.Contains(string(compose), "CINEKO_OPERATORS") {
		t.Fatal("docker-compose.yml still sets CINEKO_OPERATORS; operators come from the operate permission")
	}
}
