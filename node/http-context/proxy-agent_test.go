package http_context

import (
	"slices"
	"testing"
	"time"

	"github.com/valyala/fasthttp"
)

func TestRequestAgentResponseHeaders(t *testing.T) {
	var response fasthttp.Response
	response.Header.Add("Link", "</first>; rel=preload")
	response.Header.Add("Link", "</second>; rel=preload")
	response.Header.Set("X-Upstream", "first")

	agent := newRequestAgent(nil, "", "", &response.Header, time.Time{}, time.Time{})
	response.Reset()
	response.Header.Set("Link", "</third>; rel=preload")
	response.Header.Set("X-Upstream", "other")

	headers := agent.ResponseHeaders()
	if got, want := headers.Values("Link"), []string{"</first>; rel=preload", "</second>; rel=preload"}; !slices.Equal(got, want) {
		t.Errorf("Link headers = %q, want %q", got, want)
	}
	if got := headers.Get("X-Upstream"); got != "first" {
		t.Errorf("X-Upstream = %q, want first", got)
	}
}
