package upstream

import (
	"errors"
	"strings"
	"testing"
)

func TestCodexReadImageResponseFailedStructuredError(t *testing.T) {
	c := &CodexAPI{}
	sse := "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"Too many requests\",\"resets_at\":1797500000,\"resets_in_seconds\":900}}}\n\ndata: [DONE]\n"
	_, err := c.ReadImage(strings.NewReader(sse))
	if err == nil {
		t.Fatal("expected error for response.failed")
	}
	var ce *CodexStreamError
	if !errors.As(err, &ce) {
		t.Fatalf("expected *CodexStreamError, got %T %v", err, err)
	}
	if ce.Code != "rate_limit_exceeded" || ce.ResetsAt != 1797500000 || ce.ResetsInSeconds != 900 {
		t.Fatalf("unexpected CodexStreamError: %+v", ce)
	}
}

func TestReadConversationSSEWithRequireTextFalseSurfacesUpstreamError(t *testing.T) {
	sse := "data: {\"conversation_id\":\"cid-1\",\"error_code\":\"rate_limit_reached\"}\n\ndata: [DONE]\n"
	cid, _, err := readConversationSSEWithMessage(strings.NewReader(sse), nil, false)
	if err == nil {
		t.Fatal("expected inline upstream error to surface even when requireText=false")
	}
	if cid != "cid-1" || !strings.Contains(err.Error(), "rate_limit_reached") {
		t.Fatalf("unexpected result: cid=%q err=%v", cid, err)
	}
}

func TestIsTransientUpstreamError429Scoping(t *testing.T) {
	if isTransientUpstreamError(&UpstreamHTTPError{Context: "/backend-api/f/conversation/prepare", StatusCode: 429}) {
		t.Fatal("prepare 429 must NOT retry inside requestRetry")
	}
	if !isTransientUpstreamError(&UpstreamHTTPError{Context: "/backend-api/conversations/cid-1", StatusCode: 429}) {
		t.Fatal("post-generation conversation polling 429 must remain retryable")
	}
	if !isTransientUpstreamError(&UpstreamHTTPError{Context: "/backend-api/files/download/f1", StatusCode: 429}) {
		t.Fatal("post-generation download 429 must remain retryable")
	}
}
