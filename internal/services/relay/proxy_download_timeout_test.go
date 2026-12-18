package relay

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The forward timeout is the one proxy setting that silently truncates a large file, and
// its exemptions are the whole point of this card. Asserting them as DATA keeps the test
// fast (waiting out the real 60 s default would stall CI) and keeps the rule readable.

func TestForwardTimeoutExemptsFileDownloads(t *testing.T) {
	proxy := &ProxyHandler{}

	req := httptest.NewRequest(http.MethodGet, FileDownloadPath+"?path=big.bin", nil)
	// Zero means "follow the client context": no proxy-imposed deadline. A multi-GB file
	// over a slow link legitimately outlives any fixed request budget.
	if got := proxy.forwardTimeout(req, FileDownloadPath); got != 0 {
		t.Fatalf("a GET download must not be bounded by the forward timeout, got %v", got)
	}

	// The exemption is deliberately keyed on GET: the route is GET-only, so anything else
	// on that path is not a download and must stay bounded rather than inheriting the
	// exemption from the path alone.
	post := httptest.NewRequest(http.MethodPost, FileDownloadPath, nil)
	if got := proxy.forwardTimeout(post, FileDownloadPath); got != defaultForwardTimeout {
		t.Fatalf("a non-GET on the download path must keep the default timeout, got %v", got)
	}
}

func TestForwardTimeoutKeepsOrdinaryRequestsBounded(t *testing.T) {
	proxy := &ProxyHandler{}

	// A large file is exempt; a small JSON read is not. Without this the exemption could
	// quietly widen to every files route and a wedged node would hang the proxy forever.
	ordinary := httptest.NewRequest(http.MethodGet, "/files/read?path=a.txt", nil)
	if got := proxy.forwardTimeout(ordinary, "/files/read"); got != defaultForwardTimeout {
		t.Fatalf("an ordinary request must keep the default timeout, got %v", got)
	}

	sse := httptest.NewRequest(http.MethodGet, "/sessions/x/events", nil)
	sse.Header.Set("Accept", "text/event-stream")
	if got := proxy.forwardTimeout(sse, "/sessions/x/events"); got != 0 {
		t.Fatalf("an SSE stream must stay exempt, got %v", got)
	}
}

func TestForwardTimeoutHonoursExplicitTimeout(t *testing.T) {
	proxy := &ProxyHandler{Timeout: 5 * time.Second}
	req := httptest.NewRequest(http.MethodGet, FileDownloadPath, nil)
	// An operator override is a deliberate choice and must not be lost to an exemption.
	if got := proxy.forwardTimeout(req, FileDownloadPath); got != 5*time.Second {
		t.Fatalf("an explicit Timeout must win, got %v", got)
	}
}

func TestRelayForwardedHeadersIncludeRange(t *testing.T) {
	// Range/If-Range can only select a byte window of a response the caller could already
	// read, so forwarding them grants no new reach — while omitting them makes a remote
	// download restart at byte 0 no matter what the node supports.
	for _, want := range []string{"Range", "If-Range"} {
		found := false
		for _, header := range relayForwardedHeaders {
			if header == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s must be forwarded so a remote download can resume", want)
		}
	}
}

func TestFileDownloadPathIsSharedWithTheNodeRoute(t *testing.T) {
	// The exemption above is keyed on this constant. If the node's route moved to a
	// different path while this stayed behind, large downloads would go back to being cut
	// at the default timeout with nothing failing loudly.
	if FileDownloadPath != "/files/download" {
		t.Fatalf("FileDownloadPath changed to %q; the httpapi route must change with it", FileDownloadPath)
	}
}
