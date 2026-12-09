package runner_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
)

const (
	databasePassword = "pa55/w0rd-never-reported"
	// Nothing listens on port 1, so each database node fails to connect and
	// reports the failure through the same path as any other node error.
	unreachablePostgresURL = "postgres://app:pa55%2Fw0rd-never-reported@127.0.0.1:1/shop?sslmode=disable"
	unreachableRedisURL    = "redis://:pa55%2Fw0rd-never-reported@127.0.0.1:1/0"
)

func databaseFlow(t *testing.T) flow.Flow {
	t.Helper()
	definition := `{
		"name":"database",
		"initialInputs":{"DATABASE_MAIN_URL":"set at launch"},
		"nodes":[
			{"id":"pg","type":"postgres","data":{"url":"{{DATABASE_MAIN_URL}}","statement":"select $1::text","params":["x"]},
			 "assertions":[],"outputs":[]},
			{"id":"rd","type":"redis","data":{"url":"{{DATABASE_MAIN_URL}}","command":"GET","args":["k"]},
			 "assertions":[],"outputs":[]}
		],
		"edges":[]}`
	parsed, err := flow.ParseFromJSON([]byte(definition))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return *parsed
}

// A database node fails with its connection URL in the driver's error text. The
// URL and its password reach no result, event, error or log line, whether or not
// the caller declared the URL a secret input.
func TestRun_DatabaseNodesNeverReportTheURLOrItsPassword(t *testing.T) {
	for _, secretKeys := range [][]string{{"DATABASE_MAIN_URL"}, nil} {
		for name, target := range map[string]string{"postgres": unreachablePostgresURL, "redis": unreachableRedisURL} {
			logs := captureLogs(t)
			observer := &recordingObserver{}
			result, err := runner.Run(databaseFlow(t), map[string]any{"DATABASE_MAIN_URL": target},
				runner.WithObserver(observer), runner.WithSecretInputKeys(secretKeys),
			)
			if result == nil {
				t.Fatalf("%s: no result: %v", name, err)
			}
			if result.Success {
				t.Fatalf("%s: the flow must fail against an unreachable server", name)
			}

			reported := []string{logs.String()}
			for _, value := range []any{result, observer.flowResult, observer.nodeResults} {
				encoded, marshalErr := json.Marshal(value)
				if marshalErr != nil {
					t.Fatalf("marshal: %v", marshalErr)
				}
				reported = append(reported, string(encoded))
			}
			if err != nil {
				reported = append(reported, err.Error())
			}
			if result.ErrorMsg != nil {
				reported = append(reported, *result.ErrorMsg)
			}
			joined := strings.Join(reported, "\n")
			for _, leak := range []string{target, databasePassword, "pa55%2Fw0rd", "app:pa55"} {
				for _, part := range reported {
					if strings.Contains(part, leak) {
						t.Errorf("%s (secret keys %v) leaked %q in %.300s", name, secretKeys, leak, part)
					}
				}
			}
			if !strings.Contains(joined, "DATABASE_UNREACHABLE") {
				t.Errorf("%s should report DATABASE_UNREACHABLE: %s", name, joined)
			}
			if len(secretKeys) > 0 && !strings.Contains(joined, redact.Mask) {
				t.Errorf("%s: the masked URL should show the mask", name)
			}
		}
	}
}

// A URL the drivers refuse to parse leaves password fragments in their error
// text; the node reports none of it.
func TestRun_DatabaseNodesNeverReportAMalformedURL(t *testing.T) {
	targets := []string{
		"postgres://app:p@ss:w0rd-leak@127.0.0.1:notaport/shop",
		"postgres://app:w0rd-leak%zz@127.0.0.1:5432/shop",
		"redis://:p@ss-w0rd-leak@127.0.0.1:notaport/0",
		"redis://:w0rd-leak%zz@127.0.0.1:6379/0",
	}
	for _, target := range targets {
		logs := captureLogs(t)
		observer := &recordingObserver{}
		result, err := runner.Run(databaseFlow(t), map[string]any{"DATABASE_MAIN_URL": target},
			runner.WithObserver(observer), runner.WithSecretInputKeys(nil),
		)
		if result == nil {
			t.Fatalf("no result: %v", err)
		}
		parts := []string{logs.String()}
		for _, value := range []any{result, observer.flowResult, observer.nodeResults} {
			encoded, marshalErr := json.Marshal(value)
			if marshalErr != nil {
				t.Fatalf("marshal: %v", marshalErr)
			}
			parts = append(parts, string(encoded))
		}
		if err != nil {
			parts = append(parts, err.Error())
		}
		joined := strings.Join(parts, "\n")
		for _, leak := range []string{target, "w0rd-leak", "p@ss"} {
			if strings.Contains(joined, leak) {
				t.Errorf("%s leaked %q", target, leak)
			}
		}
	}
}
