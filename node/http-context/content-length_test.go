package http_context

import (
	"testing"

	"github.com/valyala/fasthttp"
)

func TestRequestReaderContentLengthAfterReuse(t *testing.T) {
	var reader RequestReader
	var req fasthttp.Request
	req.Header.SetContentLength(16)
	reader.reset(&req, "127.0.0.1:1234")
	if got := reader.ContentLength(); got != 16 {
		t.Fatalf("first request length = %d, want 16", got)
	}
	reader.Finish()

	req.Reset()
	reader.reset(&req, "127.0.0.1:5678")
	if got := reader.ContentLength(); got != 0 {
		t.Errorf("empty request length after reuse = %d, want 0", got)
	}
}

func TestResponseContentLengthAfterReuse(t *testing.T) {
	var response Response
	var resp fasthttp.Response
	response.reset(&resp)
	response.SetBody([]byte("first"))
	if got := response.ContentLength(); got != 5 {
		t.Fatalf("first response length = %d, want 5", got)
	}
	response.Finish()

	resp.Reset()
	resp.Header.SetContentLength(2)
	response.reset(&resp)
	if got := response.ContentLength(); got != 2 {
		t.Errorf("second response length after reuse = %d, want 2", got)
	}
}
