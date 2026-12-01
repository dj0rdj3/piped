package notifications

import (
	"fmt"
	"strings"
	"testing"
)

func TestWebhookHeaderAndURLBoundsUseOtherwiseValidEndpoints(t *testing.T) {
	check := func(t *testing.T, endpoint Endpoint, valid bool) {
		t.Helper()
		_, err := parseEndpoint(endpoint)
		if (err == nil) != valid {
			t.Fatalf("valid=%v err=%v", valid, err)
		}
	}
	for _, count := range []int{32, 33} {
		t.Run(fmt.Sprintf("header count %d", count), func(t *testing.T) {
			headers := map[string]string{}
			for i := 0; i < count; i++ {
				headers[fmt.Sprintf("X-Fixture-%02d", i)] = "value"
			}
			check(t, Endpoint{URL: "https://example.invalid/hook", Headers: headers}, count == 32)
		})
	}
	for _, size := range []int{100, 101} {
		t.Run(fmt.Sprintf("header name %d", size), func(t *testing.T) {
			check(t, Endpoint{URL: "https://example.invalid/hook", Headers: map[string]string{strings.Repeat("A", size): "value"}}, size == 100)
		})
	}
	for _, size := range []int{8192, 8193} {
		t.Run(fmt.Sprintf("header value %d", size), func(t *testing.T) {
			check(t, Endpoint{URL: "https://example.invalid/hook", Headers: map[string]string{"X-Token": strings.Repeat("x", size)}}, size == 8192)
		})
	}
	for _, size := range []int{32768, 32769} {
		t.Run(fmt.Sprintf("total headers %d", size), func(t *testing.T) {
			headers := map[string]string{"X-A": strings.Repeat("x", 8192), "X-B": strings.Repeat("x", 8192), "X-C": strings.Repeat("x", 8192), "X-D": strings.Repeat("x", size-12-3*8192)}
			check(t, Endpoint{URL: "https://example.invalid/hook", Headers: headers}, size == 32768)
		})
	}
	for _, size := range []int{8192, 8193} {
		t.Run(fmt.Sprintf("URL bytes %d", size), func(t *testing.T) {
			base := "https://example.invalid/"
			check(t, Endpoint{URL: base + strings.Repeat("a", size-len(base))}, size == 8192)
		})
	}
	for _, value := range []string{"bad\x00value", "bad\xffvalue"} {
		check(t, Endpoint{URL: "https://example.invalid/hook", Headers: map[string]string{"X-Token": value}}, false)
	}
}

func TestExpandedWebhookValuesCannotExceedBoundsOrInjectHeaders(t *testing.T) {
	for _, size := range []int{32768, 32769} {
		value, err := expandSecrets("$token", map[string]string{"token": strings.Repeat("x", size)}, func(value string) string { return value })
		if size == 32768 && (err != nil || len(value) != size) {
			t.Fatal("valid expansion was changed", err)
		}
		if size == 32769 && err == nil {
			t.Fatal("oversized expansion accepted")
		}
	}
	for _, value := range []string{"one\r\nX-Injected: two", strings.Repeat("x", 8193)} {
		_, err := renderEndpoint(Endpoint{URL: "https://example.invalid/hook", Headers: map[string]string{"X-Token": "$token"}}, map[string]string{"token": value})
		if err == nil {
			t.Fatal("expanded header bypassed the endpoint policy")
		}
	}
	rendered, err := renderEndpoint(Endpoint{URL: "https://example.invalid/hook", Headers: map[string]string{"X-Token": "$token"}}, map[string]string{"token": "valid fixture"})
	if err != nil || rendered.Headers["X-Token"] != "valid fixture" {
		t.Fatal("valid header expansion failed", err)
	}
}
