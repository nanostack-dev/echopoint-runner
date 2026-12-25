package runtime

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/httpcall"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

func TestLogOutboundCallKeepsClearOfTheRequestLogKeys(t *testing.T) {
	var buffer bytes.Buffer
	logger := zerolog.New(&buffer)

	logOutboundCall(logger.Info(), httpcall.Event{
		NodeID: "get", Method: "GET", Host: "api.acme.com", Port: 443, PathTemplate: "/items/{id}",
		StatusCode: 0, TransportError: spi.HTTPCallErrorDNS, DurationMs: 12,
	}).Msg(outboundCallMessage)

	var fields map[string]any
	require.NoError(t, json.Unmarshal(buffer.Bytes(), &fields))
	assert.Equal(t, "api.acme.com", fields["target_host"])
	assert.InDelta(t, 443, fields["target_port"], 0)
	assert.InDelta(t, 0, fields["http_status"], 0)
	assert.Equal(t, "dns", fields["transport_error"])
	assert.Empty(t, fields["remote_ip"])
	assert.NotContains(t, fields, "response_bytes", "an SSE call has no size")
	for _, key := range []string{"status", "method", "duration", "error"} {
		assert.NotContains(t, fields, key, "the API's request-log alerts read %q", key)
	}
}
