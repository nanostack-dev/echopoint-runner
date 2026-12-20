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
			Str("organization.id", organizationID).
			Str("execution.id", job.ExecutionID.String()).
			Str("flow.id", job.FlowID.String()).
			Str("job.id", job.JobID.String()).
			Msg(outboundCallMessage)
	}
}

func logOutboundCall(event *zerolog.Event, call httpcall.Event) *zerolog.Event {
	event = event.
		Str("node.id", call.NodeID).
		Str("http.request.method", call.Method).
		Str("server.address", call.Host).
		Int("server.port", call.Port).
		Str("url.template", call.PathTemplate).
		Str("network.peer.address", call.RemoteIP).
		Int("http.response.status_code", call.StatusCode).
		Int64("duration_ms", call.DurationMs)
	if call.ResponseBytes != nil {
		event = event.Int64("http.response.body.size", *call.ResponseBytes)
	}
	if call.TransportError != "" {
		event = event.Str("error.type", string(call.TransportError))
	}
	return event
}
