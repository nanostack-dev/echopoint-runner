package testutil

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Credentials of the throwaway database containers. They are long enough for the
// redactor to learn them by value.
const (
	postgresLogin = "it-postgres-secret"
	redisLogin    = "it-redis-secret"

	// postgresReadyLines is how often the image logs it is ready: once for its
	// temporary initialization server and once for the real one.
	postgresReadyLines = 2

	databaseStartupTimeout = 90 * time.Second
	databaseTerminateWait  = 10 * time.Second
)

// databaseContainer is one lazily started container, shared by every test of
// the package that needs its image.
type databaseContainer struct {
	once      sync.Once
	container testcontainers.Container
	url       string
	err       error
}

//nolint:gochecknoglobals // containers stay alive for the whole package run
var (
	postgresContainer databaseContainer
	redisContainer    databaseContainer
	valkeyContainer   databaseContainer
)

// PostgresPassword is the password of the Postgres container's user.
func PostgresPassword() string { return postgresLogin }

// RedisPassword is the password of the Redis and Valkey containers.
func RedisPassword() string { return redisLogin }

// PostgresURL starts postgres:17-alpine on first use and returns its
// connection URL, password included. A start failure fails the test.
func PostgresURL(t *testing.T) string {
	t.Helper()
	return postgresContainer.start(t, testcontainers.ContainerRequest{
		Image:        "postgres:17-alpine",
		ExposedPorts: []string{"5432/tcp"},
		Env: map[string]string{
			"POSTGRES_USER":     "app",
			"POSTGRES_PASSWORD": postgresLogin,
			"POSTGRES_DB":       "shop",
		},
		// The image starts a temporary server first, so the log line appears twice.
		WaitingFor: wait.ForLog("database system is ready to accept connections").
			WithOccurrence(postgresReadyLines).
			WithStartupTimeout(databaseStartupTimeout),
	}, "5432", func(host, port string) string {
		return fmt.Sprintf("postgres://app:%s@%s/shop?sslmode=disable", postgresLogin, net.JoinHostPort(host, port))
	})
}

// RedisURL starts redis:7-alpine on first use and returns its URL.
func RedisURL(t *testing.T) string {
	t.Helper()
	return redisContainer.start(t, redisRequest("redis:7-alpine", "redis-server"), "6379", redisURL)
}

// ValkeyURL starts valkey/valkey:8-alpine on first use and returns its URL.
func ValkeyURL(t *testing.T) string {
	t.Helper()
	return valkeyContainer.start(t, redisRequest("valkey/valkey:8-alpine", "valkey-server"), "6379", redisURL)
}

func redisRequest(image, server string) testcontainers.ContainerRequest {
	return testcontainers.ContainerRequest{
		Image:        image,
		ExposedPorts: []string{"6379/tcp"},
		Cmd:          []string{server, "--requirepass", redisLogin},
		WaitingFor: wait.ForLog("Ready to accept connections").
			WithStartupTimeout(databaseStartupTimeout),
	}
}

func redisURL(host, port string) string {
	return fmt.Sprintf("redis://:%s@%s/0", redisLogin, net.JoinHostPort(host, port))
}

func (c *databaseContainer) start(
	t *testing.T,
	request testcontainers.ContainerRequest,
	port string,
	buildURL func(host, port string) string,
) string {
	t.Helper()
	c.once.Do(func() {
		ctx := context.Background()
		container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: request,
			Started:          true,
		})
		if err != nil {
			c.err = fmt.Errorf("start %s: %w", request.Image, err)
			return
		}
		c.container = container
		host, hostErr := container.Host(ctx)
		if hostErr != nil {
			c.err = hostErr
			return
		}
		mapped, portErr := container.MappedPort(ctx, port+"/tcp")
		if portErr != nil {
			c.err = portErr
			return
		}
		c.url = buildURL(host, mapped.Port())
		log.Info().Str("image", request.Image).Msg("Database container started")
	})
	if c.err != nil {
		t.Fatalf("database container: %v", c.err)
	}
	return c.url
}

func (c *databaseContainer) terminate() {
	if c.container == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), databaseTerminateWait)
	defer cancel()
	if err := c.container.Terminate(ctx); err != nil {
		log.Error().Err(err).Msg("Failed to terminate database container")
	}
}

func terminateDatabaseContainers() {
	postgresContainer.terminate()
	redisContainer.terminate()
	valkeyContainer.terminate()
}
