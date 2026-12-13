FROM golang:1.27.5-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /src

# cmd/runner is its own module (it carries the Tailscale client) and replaces
# the runner module with this checkout.
COPY go.mod go.sum ./
COPY cmd/runner/go.mod cmd/runner/go.sum ./cmd/runner/
RUN cd cmd/runner && go mod download

COPY . .
RUN cd cmd/runner && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o /out/echopoint-runner .

FROM alpine:3.22

# bash is for the bash node, which runs only when the operator sets
# ECHOPOINT_BASH_ENABLED=true (docs/technical/bash-node.md).
RUN apk upgrade --no-cache && apk add --no-cache bash && adduser -D -u 10001 runner \
    && mkdir -p /var/lib/echopoint-runner/tailscale \
    && chown -R runner /var/lib/echopoint-runner

# Mount a volume here and set ECHOPOINT_TAILSCALE_STATE_DIR to it to keep the
# runner's tailnet device across restarts. A new volume takes this ownership.

WORKDIR /app

COPY --from=builder /out/echopoint-runner /usr/local/bin/echopoint-runner

USER runner

ENTRYPOINT ["/usr/local/bin/echopoint-runner"]
