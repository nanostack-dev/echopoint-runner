package contracttest_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/stretchr/testify/require"
)

// specURLEnv names the Echopoint OpenAPI document the claim must satisfy.
// CI sets it to the prod API's /openapi.yaml: a runner merge releases and
// deploys to prod within minutes, so a claim the prod API refuses stops every
// self-hosted job (echopoint postmortem 2026-11-10-runner-capability-enum).
const specURLEnv = "ECHOPOINT_OPENAPI_URL"

// TestClaimBodyMatchesEchopointSpec validates the claim this build sends
// (its fields and declared capabilities) against the spec the prod API
// validates requests with, using the same validator (kin-openapi).
func TestClaimBodyMatchesEchopointSpec(t *testing.T) {
	specURL := os.Getenv(specURLEnv)
	if specURL == "" {
		t.Skipf("%s is unset; CI sets it to the prod Echopoint spec", specURLEnv)
	}

	doc := loadEchopointSpec(t, specURL)
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("opt_in_nodes=%v", enabled), func(t *testing.T) {
			validateClaim(t, doc, captureClaimRequest(t, enabled))
		})
	}
}

// validateClaim validates one claim against the spec's POST /runner/jobs/next.
func validateClaim(t *testing.T, doc *openapi3.T, claim *http.Request) {
	t.Helper()

	pathItem := doc.Paths.Find("/runner/jobs/next")
	require.NotNil(t, pathItem, "the Echopoint spec has no /runner/jobs/next")
	require.NotNil(t, pathItem.Post, "the Echopoint spec has no POST /runner/jobs/next")

	err := openapi3filter.ValidateRequest(context.Background(), &openapi3filter.RequestValidationInput{
		Request: claim,
		Route: &routers.Route{
			Spec:      doc,
			Path:      "/runner/jobs/next",
			PathItem:  pathItem,
			Method:    http.MethodPost,
			Operation: pathItem.Post,
		},
		Options: &openapi3filter.Options{
			MultiError:         true,
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
		},
	})
	require.NoError(t, err,
		"the prod Echopoint API would refuse this runner's claim with 400; "+
			"ship the API change (such as a RunnerCapability enum value) to prod before this runner change")
}

// captureClaimRequest runs a real ClaimNext against a stub control plane and
// returns the request it sent, body included. With optIns the claim also
// declares bash_node and browser_node, as a runner started with
// ECHOPOINT_BASH_ENABLED and ECHOPOINT_BROWSER_ENABLED does.
func captureClaimRequest(t *testing.T, optIns bool) *http.Request {
	t.Helper()

	var captured *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read claim body: %v", err)
		}
		captured = r.Clone(context.Background())
		captured.Body = io.NopCloser(bytes.NewReader(body))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := controlplane.NewRunnerClient(controlplane.Config{
		BaseURL: server.URL, OrganizationID: "organization", RunnerAPIKey: "runner-key",
		BashEnabled: optIns, BrowserEnabled: optIns,
	})
	_, _ = client.ClaimNext(context.Background(), controlplane.ClaimNextRequest{
		RunnerID:         "runner-contract-test",
		BootID:           uuid.New(),
		MaxParallelFlows: 4,
	})
	require.NotNil(t, captured, "ClaimNext sent no request")
	return captured
}

func loadEchopointSpec(t *testing.T, specURL string) *openapi3.T {
	t.Helper()

	doc, err := openapi3.NewLoader().LoadFromData(fetchWithRetry(t, specURL))
	require.NoError(t, err, "parse the Echopoint spec from %s", specURL)
	return doc
}

// fetchWithRetry retries network errors and 5xx: a prod redeploy or a gateway
// blip must not fail a runner PR.
func fetchWithRetry(t *testing.T, specURL string) []byte {
	t.Helper()

	client := &http.Client{Timeout: 30 * time.Second}
	var lastErr string
	for attempt := range 5 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 3 * time.Second)
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, specURL, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		switch {
		case readErr != nil:
			lastErr = readErr.Error()
		case resp.StatusCode >= http.StatusInternalServerError:
			lastErr = resp.Status
		case resp.StatusCode != http.StatusOK:
			t.Fatalf("fetch %s: %s", specURL, resp.Status)
		default:
			return body
		}
	}
	t.Fatalf("fetch %s after 5 attempts: %s", specURL, lastErr)
	return nil
}
