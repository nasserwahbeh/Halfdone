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

	placeholders := loaded.Placeholders(0, "postgres://copy")
	if filled := placeholders.Replace(loaded.App.Env["DATABASE_URL"]); filled != "postgres://copy" {
		t.Errorf("DATABASE_URL is %s", filled)
	}

	if filled := placeholders.Replace(loaded.App.Env["PAYMENTS_URL"]); filled != "http://127.0.0.1:9000/v1" {
		t.Errorf("PAYMENTS_URL is %s", filled)
	}

	if processes := loaded.ListProcesses(); len(processes) != 1 || processes[0].Name != "app" {
		t.Errorf("processes are %+v", processes)
	}

	if len(loaded.Faults) != 1 || loaded.Faults[0] != Crash || loaded.Copies != 1 || loaded.Idle != loaded.Settle {
		t.Errorf("faults %v, copies %d, idle %s", loaded.Faults, loaded.Copies, loaded.Idle)
	}
}

const systemConfig = `
database: postgres://user:secret@localhost:5432/shop
processes:
  - name: engine
    command: [docker, run, --env, "DB=postgres://u:p@host.docker.internal:{{database_port}}/shop", engine]
    kill: [docker, kill, engine]
    ready: tcp://127.0.0.1:7077
  - name: worker
    command: [python, worker.py]
    env:
      DATABASE_URL: "{{database}}"
      PAYMENTS_URL: "{{outside}}"
    ready: http://127.0.0.1:8001/health
action:
  request: {method: POST, url: "http://127.0.0.1:8001/runs/{{copy}}", body: '{"order": "{{copy}}"}'}
copies: 3
resume: nothing
done: select count(*) = 3 from orders where status = 'paid'
faults: [crash, kill, disconnect]
outage: 2s
outside:
  listen: 127.0.0.1:9000
ignore: ["dbos.*.*"]
background: [workers]
idle: 3s
`

func TestLoadSystemOfProcesses(t *testing.T) {
	loaded, err := Load(writeConfig(t, systemConfig))
	if err != nil {
		t.Fatal(err)
	}

	processes := loaded.ListProcesses()
	if len(processes) != 2 || processes[0].Name != "engine" || processes[1].Name != "worker" {
		t.Fatalf("processes are %+v", processes)
	}

	if address := loaded.ProxyAddress(1); address != "127.0.0.1:6544" {
		t.Errorf("the worker's proxy address is %s", address)
	}

	engineArguments := FillAll(loaded.Placeholders(0, "postgres://copy"), processes[0].Command)
	if engineArguments[3] != "DB=postgres://u:p@host.docker.internal:6543/shop" {
		t.Errorf("engine command is %v", engineArguments)
	}

	if filled := loaded.Placeholders(1, "postgres://copy").Replace(processes[1].Env["PAYMENTS_URL"]); filled != "http://127.0.0.1:9001" {
		t.Errorf("the worker's PAYMENTS_URL is %s", filled)
	}
}

func TestLoadRunSettings(t *testing.T) {
	loaded, err := Load(writeConfig(t, systemConfig))
	if err != nil {
		t.Fatal(err)
	}

	second := FillAction(loaded.Action, 2)
	if second.Request.URL != "http://127.0.0.1:8001/runs/2" || second.Request.Body != `{"order": "2"}` {
		t.Errorf("the second copy is %+v", second.Request)
	}

	if !loaded.Resume.DeliversNothing || loaded.Copies != 3 || len(loaded.Faults) != 3 || loaded.Outage != 2*time.Second {
		t.Errorf("resume %+v, copies %d, faults %v, outage %s", loaded.Resume, loaded.Copies, loaded.Faults, loaded.Outage)
	}

	if !MatchesPattern(loaded.Ignore[0], "dbos.workflow_status.status") || MatchesPattern(loaded.Ignore[0], "orders.id") {
		t.Errorf("ignore pattern %q matches the wrong names", loaded.Ignore[0])
	}
}

func TestLoadResumeWithItsOwnAction(t *testing.T) {
	content := strings.Replace(systemConfig, "resume: nothing", "resume:\n  command: [python, resume.py]", 1)

	loaded, err := Load(writeConfig(t, content))
	if err != nil {
		t.Fatal(err)
	}

	if loaded.Resume.DeliversNothing || loaded.Resume.Own == nil || loaded.Resume.Own.Command[1] != "resume.py" {
		t.Errorf("resume is %+v", loaded.Resume)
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
		"app and processes": {
			content: completeConfig + "processes: [{name: worker, command: [run], ready: 'tcp://127.0.0.1:1'}]\n",
			want:    []string{"either app or processes"},
		},
		"unnamed process": {
			content: strings.Replace(systemConfig, "name: worker", "name: Worker 2", 1),
			want:    []string{"processes[1].name must be"},
		},
		"unknown fault": {
			content: strings.Replace(systemConfig, "faults: [crash, kill, disconnect]", "faults: [explode]", 1),
			want:    []string{`fault "explode"`},
		},
		"unknown resume": {
			content: strings.Replace(systemConfig, "resume: nothing", "resume: later", 1),
			want:    []string{"resume must be same, nothing"},
		},
		"columns in background": {
			content: strings.Replace(systemConfig, "background: [workers]", `background: ["workflow.*.*"]`, 1),
			want:    []string{`background entry "workflow.*.*" must name tables`},
		},
		"no copies": {
			content: strings.Replace(systemConfig, "copies: 3", "copies: 0", 1),
			want:    []string{"copies must be at least 1"},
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
