package httpextractors_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/internal/logger"
	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	httpextractors "github.com/nanostack-dev/echopoint-runner/pkg/extractors/http"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() {
	// Enable debug logging with human-readable format for tests
	logger.SetDebugLogging()
}

// Helper to create a ResponseContext from an http.Response.
func createTestContext(resp *http.Response) extractors.ResponseContext {
	return extractors.NewResponseContext(resp, nil, nil)
}

// The request node keeps a smaller response body when only status and header
// extractors read the response, and it tells them by this type.
func TestHeaderExtractor_GetType(t *testing.T) {
	assert.Equal(t, spi.ExtractorTypeHeader, httpextractors.HeaderExtractor{HeaderName: "Content-Type"}.GetType())
}

func TestHeaderExtractor_Extract_Success(t *testing.T) {
	extractor := httpextractors.HeaderExtractor{HeaderName: "Content-Type"}
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":   {"application/json"},
			"Content-Length": {"1234"},
		},
	}

	result, err := extractor.Extract(createTestContext(response))

	require.NoError(t, err)
	assert.Equal(t, "application/json", result)
}

func TestHeaderExtractor_Extract_HeaderNotFound(t *testing.T) {
	extractor := httpextractors.HeaderExtractor{HeaderName: "X-Missing-Header"}
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": {"application/json"},
		},
	}

	result, err := extractor.Extract(createTestContext(response))

	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "header X-Missing-Header not found")
}

func TestHeaderExtractor_PresentEmptyHeaderExtractsAsEmptyString(t *testing.T) {
	extractor := httpextractors.HeaderExtractor{HeaderName: "x-empty"}
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"X-Empty": {""}},
	}

	result, err := extractor.Extract(createTestContext(response))

	require.NoError(t, err)
	require.IsType(t, "", result)
	assert.Empty(t, result)
}

func TestHeaderExtractor_PresentEmptyHeaderMatchesANonCanonicalKey(t *testing.T) {
	extractor := httpextractors.HeaderExtractor{HeaderName: "X-Empty"}
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"x-empty": {""}},
	}

	result, err := extractor.Extract(createTestContext(response))

	require.NoError(t, err)
	require.IsType(t, "", result)
	assert.Empty(t, result)
}

func TestHeaderExtractor_Extract_NilContext(t *testing.T) {
	extractor := httpextractors.HeaderExtractor{HeaderName: "Content-Type"}

	result, err := extractor.Extract(nil)

	require.Error(t, err)
	assert.Nil(t, result)
}

func TestHeaderExtractor_Extract_CaseInsensitivity(t *testing.T) {
	extractor := httpextractors.HeaderExtractor{HeaderName: "content-type"}
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": {"application/json"}, // Different case
		},
	}

	result, err := extractor.Extract(createTestContext(response))

	// http.Header.Get() is case-insensitive, so this should succeed
	require.NoError(t, err)
	assert.Equal(t, "application/json", result)
}

func TestHeaderExtractor_ReadsTheContractKeyHeaderName(t *testing.T) {
	extractor, err := extractors.UnmarshalExtractor([]byte(`{"type":"header","header_name":"webhook-signature"}`))
	require.NoError(t, err)
	assert.Equal(t, httpextractors.HeaderExtractor{HeaderName: "webhook-signature"}, extractor)
}

func TestHeaderExtractor_WritesTheContractKey(t *testing.T) {
	raw, err := json.Marshal(httpextractors.HeaderExtractor{HeaderName: "webhook-signature"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"header_name":"webhook-signature"}`, string(raw))
}
