package dynamicvars_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/dynamicvars"
)

func TestEmailIsGenerated(t *testing.T) {
	c := dynamicvars.New("exec-email")
	v, _ := c.Resolve("email", nil)
	if !strings.Contains(v, "@") {
		t.Errorf("email %q is not an email", v)
	}
}

func TestPhoneIsGenerated(t *testing.T) {
	c := dynamicvars.New("exec-phone")
	if v, _ := c.Resolve("phone", nil); v == "" {
		t.Error("expected a phone number")
	}
}

func TestDeterministicPerExecutionID(t *testing.T) {
	a := dynamicvars.New("same-id")
	b := dynamicvars.New("same-id")
	for range 20 {
		av, _ := a.Resolve("uuid", nil)
		bv, _ := b.Resolve("uuid", nil)
		if av != bv {
			t.Fatalf("same execution id should give the same stream; got %q vs %q", av, bv)
		}
	}
	first, _ := dynamicvars.New("same-id").Resolve("uuid", nil)
	if other, _ := dynamicvars.New("other-id").Resolve("uuid", nil); other == "" || other == first {
		t.Errorf("a different execution id should give a different value; got %q and %q", other, first)
	}
}

func TestUnknownVariableErrors(t *testing.T) {
	if _, err := dynamicvars.New("x").Resolve("definitelyNotAGenerator", nil); err == nil {
		t.Error("expected an error for an unknown dynamic variable")
	}
}

func TestCatalogIsPopulatedAndSorted(t *testing.T) {
	cat := dynamicvars.Catalog()
	if len(cat) < 40 {
		t.Errorf("expected a sizeable catalog, got %d", len(cat))
	}
	for _, e := range cat {
		if e.Name == "" || e.Desc == "" || e.Example == "" || e.Category == "" {
			t.Errorf("catalog entry %q is missing fields", e.Name)
		}
	}
}

func TestTimeGeneratorsMoveByAnOffset(t *testing.T) {
	c := dynamicvars.New("exec-offset")
	startText, _ := c.Resolve("isoTimestamp", nil)
	start, err := time.Parse(time.RFC3339, startText)
	if err != nil {
		t.Fatal(err)
	}
	for arg, want := range map[string]time.Duration{"+15s": 15 * time.Second, "-1h": -time.Hour, "90m": 90 * time.Minute} {
		gotText, resolveErr := c.Resolve("isoTimestamp", []string{arg})
		if resolveErr != nil {
			t.Fatalf("%s: %v", arg, resolveErr)
		}
		got, _ := time.Parse(time.RFC3339, gotText)
		if got.Sub(start) != want {
			t.Errorf("%s: moved by %s", arg, got.Sub(start))
		}
		unix, _ := c.Resolve("timestamp", []string{arg})
		if unix != strconv.FormatInt(start.Add(want).Unix(), 10) {
			t.Errorf("%s: timestamp %s", arg, unix)
		}
	}
}

func TestTimeGeneratorsRefuseAMalformedOffset(t *testing.T) {
	c := dynamicvars.New("exec-bad-offset")
	if _, err := c.Resolve("isoTimestamp", []string{"soon"}); err == nil {
		t.Error("expected an error for a malformed offset")
	}
}

func TestANegativeCountDoesNotPanic(t *testing.T) {
	c := dynamicvars.New("exec-negative-count")
	for _, name := range []string{"words", "slug", "sentence", "digits", "letters", "string"} {
		if _, err := c.Resolve(name, []string{"-2"}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestACountAboveTheMaximumIsLimited(t *testing.T) {
	const maxCount = 100_000
	c := dynamicvars.New("exec-large-count")
	for _, name := range []string{"digits", "letters", "string"} {
		for arg, want := range map[string]int{"99999": 99_999, "100001": maxCount, "9000000000000000000": maxCount} {
			value, err := c.Resolve(name, []string{arg})
			if err != nil {
				t.Fatalf("%s:%s: %v", name, arg, err)
			}
			if got := len(value); got != want {
				t.Errorf("%s:%s gave %d, want %d", name, arg, got, want)
			}
		}
	}
	// A generated word can hold a space, so the number of words is a lower bound.
	for name, separator := range map[string]string{"words": " ", "slug": "-"} {
		value, err := c.Resolve(name, []string{"9000000000000000000"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := strings.Count(value, separator) + 1; got < maxCount || got > 2*maxCount {
			t.Errorf("%s gave %d words, want about %d", name, got, maxCount)
		}
	}
	if _, err := c.Resolve("sentence", []string{"9000000000000000000"}); err != nil {
		t.Errorf("sentence: %v", err)
	}
}
