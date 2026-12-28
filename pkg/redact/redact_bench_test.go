package redact_test

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

// The cost of a large report must not grow with the number of secrets: a run can
// learn 500 of them, and each has many written forms.
func BenchmarkText(b *testing.B) {
	const size = 5 << 20
	random := rand.New(rand.NewPCG(1, 2))
	secretOf := func(length int) string {
		raw := make([]byte, length)
		for i := range raw {
			raw[i] = byte(random.UintN(256))
		}
		return base64.StdEncoding.EncodeToString(raw)
	}
	link := `<a href="https://app.example.com/login?next=` +
		url.QueryEscape("https://app.example.com/orders?id=4711&state="+url.QueryEscape(secretOf(32))) + `">Sign in</a>`
	bodies := map[string]string{
		"page":      strings.Repeat("<p>Order 4711 of the shop is on its way to you, dear customer.</p>\n", size/67),
		"links":     strings.Repeat(link+"\n", size/(len(link)+1)),
		"base64":    secretOf(size / 4 * 3),
		"one dense": strings.Repeat("%252F", size/5),
	}
	// Tokens of one issuer begin alike.
	const issuer = "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJpc3MiOiJodHRwczovL2V4YW1wbGUuY29tIiwi"
	bodies["tokens"] = strings.Repeat(issuer+secretOf(32)+"\n", size/(len(issuer)+45))
	for name, body := range bodies {
		for _, count := range []int{1, 50, 500} {
			b.Run(fmt.Sprint(name, "/", count, " secrets"), func(b *testing.B) {
				inputs := map[string]any{}
				var keys []string
				for i := range count {
					key := fmt.Sprint("key", i)
					inputs[key] = secretOf(32)
					if name == "tokens" {
						inputs[key] = issuer + secretOf(32)
					}
					keys = append(keys, key)
				}
				redactor := redact.New(inputs, keys)
				b.SetBytes(int64(len(body)))
				for b.Loop() {
					redactor.Text(body)
				}
			})
		}
	}
}
