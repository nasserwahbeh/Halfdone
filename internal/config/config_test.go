package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const completeConfig = `
database: postgres://user:secret@localhost:5432/shop
app:
  command: [node, server.js]
  directory: service
  env:
    DATABASE_URL: "{{database}}"
    PAYMENTS_URL: "{{outside}}/v1"
  ready: http://127.0.0.1:3000/
action:
  request: {method: POST, url: "http://127.0.0.1:3000/orders"}
outside:
  listen: 127.0.0.1:9000
settle: 750ms
`

func TestLoadCompleteConfig(t *testing.T) {
	path := writeConfig(t, completeConfig)

	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if loaded.Settle != 750*time.Millisecond || loaded.Timeout != defaultTimeout || loaded.Proxy != defaultProxyAddress {
		t.Errorf("settle %s, timeout %s, proxy %s", loaded.Settle, loaded.Timeout, loaded.Proxy)
	}

	if want := filepath.Join(filepath.Dir(path), "service"); loaded.ResolveDirectory(loaded.App.Directory) != want {
		t.Errorf("directory is %s, want %s", loaded.ResolveDirectory(loaded.App.Directory), want)
	}

	environment := loaded.FillEnvironment("postgres://copy")
	if environment["DATABASE_URL"] != "postgres://copy" || environment["PAYMENTS_URL"] != "http://127.0.0.1:9000/v1" {
		t.Errorf("environment is %v", environment)
	}
}

func TestLoadFillsInEnvironmentVariables(t *testing.T) {
	t.Setenv("SHOP_PASSWORD", "hunter2")

	loaded, err := Load(writeConfig(t, strings.Replace(completeConfig, "secret", "${SHOP_PASSWORD}", 1)))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(loaded.Database, "user:hunter2@") {
		t.Errorf("database is %s", loaded.Database)
	}
}

func TestLoadExplainsMistakes(t *testing.T) {
	tests := map[string]struct {
		content string
		want    []string
	}{
		"empty": {
			content: "{}",
			want:    []string{"database must look like", "app.command is required", "app.ready must be", "either a request or a command"},
		},
		"misspelled key": {
			content: strings.Replace(completeConfig, "settle:", "setle:", 1),
			want:    []string{"setle"},
		},
		"variable that is not set": {
			content: strings.Replace(completeConfig, "secret", "${HALFDONE_NO_SUCH_VARIABLE}", 1),
			want:    []string{"HALFDONE_NO_SUCH_VARIABLE is not set"},
		},
		"request without url": {
			content: strings.Replace(completeConfig, `, url: "http://127.0.0.1:3000/orders"`, "", 1),
			want:    []string{"needs a method and a url"},
		},
		"incomplete reply": {
			content: strings.Replace(completeConfig, "settle:", "  replies: [{method: POST}]\nsettle:", 1),
			want:    []string{"outside.replies[0] needs"},
		},
		"column without table": {
			content: completeConfig + "ignore: [created_at]\n",
			want:    []string{"must look like table.column"},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeConfig(t, test.content))
			if err == nil {
				t.Fatal("no mistake was reported")
			}

			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q does not mention %q", err, want)
				}
			}
		})
	}
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "halfdone.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}
