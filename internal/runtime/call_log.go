package runtime

import (
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/httpcall"
)

// outboundCallMessage is the message of the line logged for every HTTP call a
// flow step sends. Echopoint's API logs the same message and fields for every
// call it records, so one query reads both.
const outboundCallMessage = "outbound http call"

// callLogger logs one line per outbound HTTP call of a job, so an operator
// can see which hosts each execution reached. It never logs the URL's query
// string, headers or bodies.
func callLogger(organizationID string, job *controlplane.ClaimedJob) httpcall.Observer {
	return func(call httpcall.Event) {
		logOutboundCall(log.Info(), call).
			Str("org_id", organizationID).
			Str("execution_id", job.ExecutionID.String()).
			Str("flow_id", job.FlowID.String()).
			Str("job_id", job.JobID.String()).
			Msg(outboundCallMessage)
	}
}

func logOutboundCall(event *zerolog.Event, call httpcall.Event) *zerolog.Event {
	event = event.
		Str("node_id", call.NodeID).
		Str("http_method", call.Method).
		Str("target_host", call.Host).
		Int("target_port", call.Port).
		Str("path_template", call.PathTemplate).
		Str("remote_ip", call.RemoteIP).
		Int("http_status", call.StatusCode).
		Int64("duration_ms", call.DurationMs)
	if call.ResponseBytes != nil {
		event = event.Int64("response_bytes", *call.ResponseBytes)
	}
	if call.TransportError != "" {
		event = event.Str("transport_error", string(call.TransportError))
	}
	return event
}
