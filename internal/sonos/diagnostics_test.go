package sonos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestActionDiagnosticsDistinguishResponseBodyWithoutSecrets(t *testing.T) {
	const secret = "synthetic-private-token"
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	defer slog.SetDefault(previous)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		fmt.Fprint(w, "<Envelope>")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	c := New(Config{Timeout: 30 * time.Millisecond})
	d := Device{Services: map[string]Service{"AVTransport": {Type: "urn:schemas-upnp-org:service:AVTransport:1", ControlURL: server.URL + "/" + secret}}}
	_, e := c.call(context.Background(), d, "AVTransport", "Stop", instance())
	var action *ActionError
	if !errors.As(e, &action) || action.Action != "Stop" || action.Phase != "response_body" || action.Elapsed < 20*time.Millisecond {
		t.Fatalf("response stage context: %#v %v", action, e)
	}
	if !errors.Is(e, context.DeadlineExceeded) {
		t.Fatalf("deadline chain lost: %v", e)
	}
	if strings.Contains(e.Error(), secret) || strings.Contains(output.String(), secret) || strings.Contains(output.String(), server.URL) || strings.Contains(output.String(), "<Envelope>") {
		t.Fatalf("diagnostic exposed request/response contents: %s", output.String())
	}
	if !strings.Contains(output.String(), `"action":"Stop"`) || !strings.Contains(output.String(), `"phase":"response_body"`) {
		t.Fatalf("missing structured action timing: %s", output.String())
	}
}
