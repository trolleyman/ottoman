package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestAlternateAgentRoutesHTTPAndWebSocket(t *testing.T) {
	status := http.StatusOK
	alternate := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/health" {
			t.Errorf("probe path: %s", r.URL.Path)
		}
		w.WriteHeader(status)
	}))
	defer alternate.Close()
	alt, err := url.Parse(alternate.URL + "/agent")
	if err != nil {
		t.Fatal(err)
	}
	primary, err := url.Parse("http://linux.example")
	if err != nil {
		t.Fatal(err)
	}
	c := &Controller{client: alternate.Client(), agentBase: primary, alternateBase: alt}
	c.probeAlternate(t.Context())
	if got := c.agentURL("/api/layouts"); got != alternate.URL+"/agent/api/layouts" {
		t.Fatal(got)
	}
	if got := c.agentWebSocketURL("/api/trackpad"); got != "wss://"+alt.Host+"/agent/api/trackpad" {
		t.Fatal(got)
	}
	status = http.StatusServiceUnavailable
	c.probeAlternate(t.Context())
	if got := c.agentURL("/api/layouts"); got != "http://linux.example/api/layouts" {
		t.Fatal(got)
	}
	if got := c.agentWebSocketURL("/api/trackpad"); got != "ws://linux.example/api/trackpad" {
		t.Fatal(got)
	}
}

// The OS that isn't booted never answers, and requests must not wait for it.
func TestUnreachableAlternateNeverDelaysRequests(t *testing.T) {
	probing := make(chan struct{}, 1)
	alternate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probing <- struct{}{}
		<-r.Context().Done()
	}))
	defer alternate.Close()
	alt, _ := url.Parse(alternate.URL)
	primary, _ := url.Parse("http://linux.example")
	c := &Controller{client: alternate.Client(), agentBase: primary, alternateBase: alt}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.startAlternateProbe(ctx)
	<-probing

	start := time.Now()
	if got := c.agentWebSocketURL("/api/trackpad"); got != "ws://linux.example/api/trackpad" {
		t.Fatal(got)
	}
	if took := time.Since(start); took > alternateProbeTimeout/4 {
		t.Fatalf("waited %s on the probe", took)
	}
}
