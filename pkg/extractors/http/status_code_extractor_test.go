package httpextractors_test

import (
	"net/http"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/internal/logger"
	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	httpextractors "github.com/nanostack-dev/echopoint-runner/pkg/extractors/http"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() {
	// Enable debug logging with human-readable format for tests
	logger.SetDebugLogging()
}

func TestStatusCodeExtractor_Extract_Success(t *testing.T) {
	extractor := httpextractors.StatusCodeExtractor{}
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": {"application/json"},
		},
	}

	result, err := extractor.Extract(extractors.NewResponseContext(response, nil, nil))

	require.NoError(t, err)
	assert.Equal(t, 200, result)
}

func TestStatusCodeExtractor_Extract_NilContext(t *testing.T) {
	extractor := httpextractors.StatusCodeExtractor{}

	result, err := extractor.Extract(nil)

	require.Error(t, err)
	assert.Nil(t, result)
}
